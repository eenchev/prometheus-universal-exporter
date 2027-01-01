package imap

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
	"github.com/eenchev/prometheus-universal-exporter/internal/testutil"
)

// imapStub is a mail server as the tests need one: it greets, answers
// CAPABILITY, begins TLS on STARTTLS, takes the account user and pass by
// LOGIN and by AUTHENTICATE PLAIN, answers STATUS and LIST from boxes and
// GETQUOTAROOT with a quota, and keeps every line it was sent.
type imapStub struct {
	*testutil.TCPStub
	mu    sync.Mutex
	lines []string
	// What it offers: STARTTLS before TLS, and these beside IMAP4rev1,
	// before a login and after it.
	startTLS    bool
	offers      string
	offersAfter string
	user, pass  string
	token       string
	greeting    string
	// searches are the message numbers each search's criteria match, in
	// the mailbox EXAMINE opened; criteria it does not know are refused.
	searches map[string]string
	// dates are the arrival dates FETCH answers, by mailbox and message.
	dates map[string]string
	// refuseQuota answers GETQUOTAROOT with NO.
	refuseQuota bool
	// silent answers no LOGOUT.
	silent bool
	// boxes are its mailboxes in the order LIST gives them: the name as
	// the server writes it, its flags, and the counts of its STATUS, ""
	// for one STATUS is refused for.
	boxes []imapStubBox
}

type imapStubBox struct{ written, flags, status string }

func (s *imapStub) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func (s *imapStub) serve(conn net.Conn, upgrade func() (net.Conn, error)) {
	reader := bufio.NewReader(conn)
	say := func(text string) { _, _ = fmt.Fprint(conn, text+"\r\n") }
	read := func() (string, bool) {
		line, err := reader.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if err == nil {
			s.mu.Lock()
			s.lines = append(s.lines, line)
			s.mu.Unlock()
		}
		return line, err == nil
	}
	secure, in, examined := false, false, ""
	say(s.greeting)
	for {
		line, ok := read()
		if !ok {
			return
		}
		tag, rest, _ := strings.Cut(line, " ")
		verb, args, _ := strings.Cut(rest, " ")
		login := func(accepted bool) {
			if in = accepted; accepted {
				say(tag + " OK [CAPABILITY IMAP4rev1] Logged in")
			} else {
				say(tag + " NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)")
			}
		}
		switch strings.ToUpper(verb) {
		case "CAPABILITY":
			offered := "IMAP4rev1 " + s.offers
			if in {
				offered = "IMAP4rev1 " + s.offersAfter
			}
			if s.startTLS && !secure {
				offered += " STARTTLS"
			}
			say("* CAPABILITY " + strings.TrimSpace(offered))
			say(tag + " OK done")
		case "STARTTLS":
			say(tag + " OK begin TLS")
			upgraded, err := upgrade()
			if err != nil {
				return
			}
			conn, reader, secure = upgraded, bufio.NewReader(upgraded), true
		case "LOGIN":
			login(args == `"`+s.user+`" "`+strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s.pass)+`"`)
		case "AUTHENTICATE":
			mechanism, initial, _ := strings.Cut(args, " ")
			if initial == "" && mechanism != "CRAM-MD5" {
				say("+ ")
				initial, _ = read()
			}
			b64 := func(text string) string { return base64.StdEncoding.EncodeToString([]byte(text)) }
			switch mechanism {
			case "PLAIN":
				login(initial == b64("\x00"+s.user+"\x00"+s.pass))
			case "XOAUTH2":
				accepted := initial == b64("user="+s.user+"\x01auth=Bearer "+s.token+"\x01\x01")
				if !accepted {
					// The error, which the client answers with an empty line.
					say("+ " + b64(`{"status":"400","schemes":"Bearer"}`))
					_, _ = read()
				}
				login(accepted)
			case "OAUTHBEARER":
				host, port, _ := net.SplitHostPort(s.Addr)
				accepted := initial == b64("n,a="+s.user+",\x01host="+host+"\x01port="+port+"\x01auth=Bearer "+s.token+"\x01\x01")
				if !accepted {
					// The error, which the client answers with one byte.
					say("+ " + b64(`{"status":"invalid_token"}`))
					_, _ = read()
				}
				login(accepted)
			case "CRAM-MD5":
				// The server speaks first: what came in the command is
				// no answer to a challenge it had not made.
				challenge := "<1896.697170952@postoffice.reston.mci.net>"
				if strings.Contains(args, " ") {
					login(false)
					break
				}
				say("+ " + b64(challenge))
				answer, _ := read()
				login(answer == testutil.CRAMMD5(s.user, s.pass, challenge))
			default:
				login(false)
			}
		case "STATUS":
			name := args[:strings.LastIndex(args, " (")]
			answered := false
			for _, box := range s.boxes {
				if `"`+box.written+`"` == name && box.status != "" {
					say("* STATUS " + name + " (" + box.status + ")")
					answered = true
				}
			}
			if answered {
				say(tag + " OK STATUS completed")
			} else {
				say(tag + " NO [NONEXISTENT] Unknown Mailbox: " + name + " (Failure)")
			}
		case "LIST":
			for i, box := range s.boxes {
				if i == 1 {
					// One name as a literal, as some servers send them.
					say(fmt.Sprintf(`* LIST (%s) "/" {%d}`, box.flags, len(box.written)))
					_, _ = fmt.Fprint(conn, box.written)
					say("")
					continue
				}
				say(`* LIST (` + box.flags + `) "/" "` + box.written + `"`)
			}
			say(tag + " OK LIST completed")
		case "EXAMINE":
			examined = ""
			for _, box := range s.boxes {
				if `"`+box.written+`"` == args && box.status != "" {
					examined = box.written
				}
			}
			if examined == "" {
				say(tag + " NO [NONEXISTENT] Unknown Mailbox: " + args + " (Failure)")
				break
			}
			say("* 12 EXISTS")
			say("* OK [UIDVALIDITY 7] UIDs valid")
			say(tag + " OK [READ-ONLY] " + examined + " selected. (Success)")
		case "SEARCH":
			criteria, counted := strings.CutPrefix(args, "RETURN (COUNT) ")
			first := false
			if !counted {
				criteria, first = strings.CutPrefix(args, "RETURN (COUNT MIN) ")
				counted = first
			}
			matches, known := s.searches[examined+": "+criteria]
			switch {
			case examined == "":
				say(tag + " BAD no mailbox is selected")
			case matches == "+":
				say("+ Ready for additional command text")
			case !known:
				say(tag + " BAD Could not parse command")
			case counted:
				// MIN is left out where nothing matches, as RFC 4731 has it.
				lowest := ""
				if numbers := strings.Fields(matches); first && len(numbers) > 0 {
					lowest = " MIN " + numbers[0]
				}
				say(fmt.Sprintf(`* ESEARCH (TAG "%s") COUNT %d%s`, tag, len(strings.Fields(matches)), lowest))
				say(tag + " OK SEARCH completed (Success)")
			default:
				say(strings.TrimSpace("* SEARCH " + matches))
				say(tag + " OK SEARCH completed (Success)")
			}
		case "FETCH":
			number, items, _ := strings.Cut(args, " ")
			date, known := s.dates[examined+": "+number]
			switch {
			case items != "(INTERNALDATE)":
				say(tag + " BAD only the arrival date is asked for here")
			case !known:
				say(tag + " NO [NONEXISTENT] no such message")
			default:
				// With a flag update no client asked for, as servers send.
				say("* " + number + " FETCH (FLAGS (\\Seen))")
				say("* " + number + ` FETCH (INTERNALDATE "` + date + `")`)
				say(tag + " OK FETCH completed (Success)")
			}
		case "GETQUOTAROOT":
			if s.refuseQuota {
				say(tag + " NO [NONEXISTENT] no such mailbox")
				continue
			}
			say(`* QUOTAROOT ` + args + ` ""`)
			say(`* QUOTA "" (STORAGE 1024 15728640 MESSAGE 12 1000)`)
			say(tag + " OK done")
		case "LOGOUT":
			if s.silent {
				continue
			}
			say("* BYE bye")
			say(tag + " OK done")
			return
		default:
			say(tag + " BAD unknown command")
		}
	}
}

// newIMAPStub starts the server, as configure changed it before it took a
// connection.
func newIMAPStub(t *testing.T, configure ...func(*imapStub)) *imapStub {
	t.Helper()
	s := &imapStub{startTLS: true, offers: "SASL-IR AUTH=PLAIN", offersAfter: "QUOTA STATUS=SIZE", user: "me@example.com", pass: `app "pass" word`, token: "ya29.token", greeting: "* OK [CAPABILITY IMAP4rev1 AUTH=PLAIN] mail.test ready",
		boxes: []imapStubBox{
			{"INBOX", `\HasNoChildren`, "MESSAGES 12 UNSEEN 3 RECENT 1 UIDNEXT 44 UIDVALIDITY 7 SIZE 123456"},
			{"Sent Mail", `\Sent \HasNoChildren`, "MESSAGES 5 UNSEEN 0 RECENT 0 UIDNEXT 6 UIDVALIDITY 8 SIZE 50"},
			{"[Gmail]", `\Noselect \HasChildren`, ""},
			{"Entw&APw-rfe", `\Drafts`, "MESSAGES 1 UNSEEN 1 RECENT 0 UIDNEXT 2 UIDVALIDITY 9"},
			{"Gone", ``, ""},
		},
		searches: map[string]string{
			"INBOX: UNANSWERED BEFORE 8-Nov-2026":     "2 5 9",
			"INBOX: FLAGGED":                          "",
			`INBOX: FROM "billing (ops)@example.com"`: "4",
			"Sent Mail: ALL":                          "1 2 3 4 5",
		},
		dates: map[string]string{"INBOX: 2": " 7-Nov-2026 22:30:15 +0200", "Sent Mail: 1": "01-Oct-2026 00:00:00 +0000", "INBOX: 4": "not a date"}}
	for _, fn := range configure {
		fn(s)
	}
	s.TCPStub = testutil.NewStartTLSStub(t, s.serve)
	return s
}

// imapCollector is a validated imap collector of the stub, changed by
// change first, which verifies the stub's certificate.
func imapCollector(t *testing.T, s *imapStub, own IMAPConfig, change ...func(*model.RequestConfig)) *model.Collector {
	t.Helper()
	c := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: fetch.RequestTypeIMAP, Own: own}}
	if s != nil {
		c.Request.TLS = model.TLSConfig{CAFile: s.CAFile}
	}
	for _, fn := range change {
		fn(&c.Request)
	}
	if err := fetch.ValidateRequest(c); err != nil {
		t.Fatal(err)
	}
	return c
}

func imapDoc(t *testing.T, c *model.Collector, target string, overrides fetch.RequestOverrides) imapDocument {
	t.Helper()
	resp, err := fetch.FetchCollector(context.Background(), target, c, overrides, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc imapDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil {
		t.Fatalf("%v: %s", err, resp.Body)
	}
	return doc
}

func imapPassword(t *testing.T) string {
	t.Helper()
	return testutil.WriteFile(t, "password", `app "pass" word`+"\n")
}

// Without an account a scrape reads the greeting, begins TLS where it is
// offered and asks for the capabilities again within it: the document
// holds the greeting's text, that the session is over TLS by STARTTLS, and
// the capabilities, in upper case and sorted, and no mailbox.
func TestAnIMAPScrapeReadsTheGreetingAndTheCapabilities(t *testing.T) {
	s := newIMAPStub(t)
	doc := imapDoc(t, imapCollector(t, s, IMAPConfig{}), s.Addr, fetch.RequestOverrides{})
	if doc.Greeting != "[CAPABILITY IMAP4rev1 AUTH=PLAIN] mail.test ready" || !doc.TLS || !doc.StartTLS || doc.Authenticated || len(doc.Mailboxes) != 0 || len(doc.Quota) != 0 {
		t.Errorf("the document is %+v", doc)
	}
	if got := strings.Join(doc.Capabilities, " "); got != "AUTH=PLAIN IMAP4REV1 SASL-IR" {
		t.Errorf("the capabilities are %s", got)
	}
	if sent := strings.Join(s.sent(), "|"); sent != "a1 CAPABILITY|a2 STARTTLS|a3 CAPABILITY|a4 LOGOUT" {
		t.Errorf("the server was sent %s", sent)
	}
}

// A scrape with an account logs in, by AUTHENTICATE PLAIN with its
// credential in the command where the server takes that, in a line of its
// own where it does not, and by LOGIN where the server offers no PLAIN,
// each as the stub checks it byte for byte; asks for the capabilities
// again; and asks STATUS of INBOX when the collector names no mailbox. The
// counts are in the document, the size where the server counts one.
func TestAnIMAPScrapeLogsInAndCountsTheInbox(t *testing.T) {
	password := imapPassword(t)
	for name, tc := range map[string]struct{ offers, how string }{
		"plain in the command": {"SASL-IR AUTH=PLAIN", "a4 AUTHENTICATE PLAIN "},
		"plain in a line":      {"AUTH=PLAIN", "a4 AUTHENTICATE PLAIN|"},
		"login":                {"AUTH=XOAUTH2", `a4 LOGIN "me@example.com" "app \"pass\" word"`},
	} {
		s := newIMAPStub(t, func(s *imapStub) { s.offers = tc.offers })
		doc := imapDoc(t, imapCollector(t, s, IMAPConfig{}, testutil.WithAccount("me@example.com", password)), s.Addr, fetch.RequestOverrides{})
		sent := strings.Join(s.sent(), "|")
		if !doc.Authenticated || !strings.Contains(sent, tc.how) || !strings.HasSuffix(sent, `CAPABILITY|a6 STATUS "INBOX" (MESSAGES UNSEEN RECENT UIDNEXT UIDVALIDITY SIZE)|a7 LOGOUT`) {
			t.Errorf("%s: authenticated %v, sent %s", name, doc.Authenticated, sent)
		}
		if got := strings.Join(doc.Capabilities, " "); got != "IMAP4REV1 QUOTA STATUS=SIZE" {
			t.Errorf("%s: the capabilities after the login are %s", name, got)
		}
		if len(doc.Mailboxes) != 1 {
			t.Fatalf("%s: the mailboxes are %+v", name, doc.Mailboxes)
		}
		box := doc.Mailboxes[0]
		if box.Name != "INBOX" || !box.OK || *box.Messages != 12 || *box.Unseen != 3 || *box.Recent != 1 || *box.UIDNext != 44 || *box.UIDValidity != 7 || *box.Size != 123456 {
			t.Errorf("%s: INBOX is %+v", name, box)
		}
	}
}

// request.auth names the login: xoauth2 sends the account and an OAuth 2.0
// access token, here read from a file at each scrape, in the command where
// the server takes it there and in a line of its own where it does not,
// as the stub checks byte for byte; login and plain are each used when
// named. A token the server refuses fails the scrape without the token,
// after the empty line that ends the refusal, and a mechanism the server
// does not offer fails it before anything of the account is sent.
func TestAnIMAPScrapeLogsInWithTheMechanismItNames(t *testing.T) {
	token := testutil.WriteFile(t, "token", "ya29.token\n")
	password := imapPassword(t)
	for name, tc := range map[string]struct {
		offers string
		change func(*model.RequestConfig)
		sent   string
	}{
		"xoauth2 in the command":     {"SASL-IR AUTH=PLAIN AUTH=XOAUTH2", testutil.WithLogin("", &model.XOAuth2Config{TokenFile: token}, testutil.WithAccount("me@example.com", "")), "a4 AUTHENTICATE XOAUTH2 dXNlcj1tZUBleGFtcGxlLmNvbQFhdXRoPUJlYXJlciB5YTI5LnRva2VuAQE=|a5 CAPABILITY"},
		"xoauth2 in a line":          {"AUTH=XOAUTH2", testutil.WithLogin("xoauth2", &model.XOAuth2Config{TokenFile: token}, testutil.WithAccount("me@example.com", "")), "a4 AUTHENTICATE XOAUTH2|dXNlcj1tZUBleGFtcGxlLmNvbQFhdXRoPUJlYXJlciB5YTI5LnRva2VuAQE=|a5 CAPABILITY"},
		"login when named":           {"SASL-IR AUTH=PLAIN", testutil.WithLogin("login", nil, testutil.WithAccount("me@example.com", password)), `a4 LOGIN "me@example.com" "app \"pass\" word"|a5 CAPABILITY`},
		"plain when named":           {"SASL-IR AUTH=PLAIN AUTH=XOAUTH2", testutil.WithLogin("plain", nil, testutil.WithAccount("me@example.com", password)), "a4 AUTHENTICATE PLAIN "},
		"cram-md5, the server first": {"SASL-IR AUTH=PLAIN AUTH=CRAM-MD5", testutil.WithLogin("cram-md5", nil, testutil.WithAccount("me@example.com", password)), "a4 AUTHENTICATE CRAM-MD5|" + testutil.CRAMMD5("me@example.com", `app "pass" word`, "<1896.697170952@postoffice.reston.mci.net>") + "|a5 CAPABILITY"},
		"oauthbearer":                {"SASL-IR AUTH=OAUTHBEARER", testutil.WithLogin("oauthbearer", &model.XOAuth2Config{TokenFile: token}, testutil.WithAccount("me@example.com", "")), "a4 AUTHENTICATE OAUTHBEARER bixh"},
	} {
		s := newIMAPStub(t, func(s *imapStub) { s.offers = tc.offers })
		doc := imapDoc(t, imapCollector(t, s, IMAPConfig{}, tc.change), s.Addr, fetch.RequestOverrides{})
		if sent := strings.Join(s.sent(), "|"); !doc.Authenticated || len(doc.Mailboxes) != 1 || !strings.Contains(sent, tc.sent) {
			t.Errorf("%s: authenticated %v, sent %s", name, doc.Authenticated, sent)
		}
	}
	stale := testutil.WriteFile(t, "stale", "ya29.stale\n")
	s := newIMAPStub(t, func(s *imapStub) { s.offers = "SASL-IR AUTH=XOAUTH2" })
	ctx, trace := fetch.WithRequestTrace(context.Background())
	_, err := fetch.FetchCollector(ctx, s.Addr, imapCollector(t, s, IMAPConfig{}, testutil.WithLogin("", &model.XOAuth2Config{TokenFile: stale}, testutil.WithAccount("me@example.com", ""))), fetch.RequestOverrides{}, nil)
	sent := strings.Join(s.sent(), "|")
	if err == nil || !strings.Contains(err.Error(), "refused AUTHENTICATE XOAUTH2 for me@example.com with NO [AUTHENTICATIONFAILED]") || !strings.HasSuffix(sent, "|") {
		t.Errorf("a refused token: err=%v, sent %s", err, sent)
	}
	if shown := fmt.Sprint(err, trace.Requests()); strings.Contains(shown, "ya29") || strings.Contains(shown, base64.StdEncoding.EncodeToString([]byte("user=me@example.com\x01auth=Bearer ya29.stale\x01\x01"))) || !strings.Contains(shown, "AUTHENTICATE XOAUTH2 ***") {
		t.Errorf("the error or the trace holds the token, or does not mask it: %s", shown)
	}
	plain := newIMAPStub(t, func(s *imapStub) { s.offers = "AUTH=PLAIN" })
	_, err = fetch.FetchCollector(context.Background(), plain.Addr, imapCollector(t, plain, IMAPConfig{}, testutil.WithLogin("", &model.XOAuth2Config{TokenFile: token}, testutil.WithAccount("me@example.com", ""))), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "does not offer AUTH=XOAUTH2, which request.auth asks for") || strings.Contains(strings.Join(plain.sent(), "|"), "AUTHENTICATE") {
		t.Errorf("a mechanism that is not offered: err=%v, sent %v", err, plain.sent())
	}
}

// A server that refuses GETQUOTAROOT leaves the quota an empty list in the
// document, as one that has no QUOTA does, and fails nothing.
func TestARefusedIMAPQuotaIsAnEmptyList(t *testing.T) {
	s := newIMAPStub(t, func(s *imapStub) { s.refuseQuota = true })
	c := imapCollector(t, s, IMAPConfig{Mailboxes: []string{"INBOX"}, Quota: true}, testutil.WithAccount("me@example.com", imapPassword(t)))
	resp, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resp.Body), `"quota":[]`) || !strings.Contains(strings.Join(s.sent(), "|"), "GETQUOTAROOT") {
		t.Errorf("the document is %s", resp.Body)
	}
}

// A mailbox named by a pattern is listed, and each mailbox of the list
// that can be selected is asked about, with its flags: a name that came as
// a literal, one in modified UTF-7, which is decoded for the document and
// encoded for STATUS, and one the server refuses STATUS for, which is in
// the document with what the server said and fails nothing. A mailbox is
// asked about once, however often it is named, and a placeholder of a name
// is filled from the probe. The quota is read where the collector asks.
func TestAnIMAPScrapeListsAndCountsMailboxes(t *testing.T) {
	s := newIMAPStub(t)
	c := imapCollector(t, s, IMAPConfig{Mailboxes: []string{"INBOX", "*", "{{param_box}}"}, Quota: true}, testutil.WithAccount("me@example.com", imapPassword(t)))
	doc := imapDoc(t, c, s.Addr, fetch.RequestOverrides{Params: map[string]string{"param_box": "Entwürfe"}})
	var names []string
	for _, box := range doc.Mailboxes {
		names = append(names, box.Name)
	}
	if got := strings.Join(names, "|"); got != "INBOX|Sent Mail|Entwürfe|Gone" {
		t.Fatalf("the mailboxes are %s: %+v", got, doc.Mailboxes)
	}
	sent, drafts, gone := doc.Mailboxes[1], doc.Mailboxes[2], doc.Mailboxes[3]
	if !sent.OK || *sent.Messages != 5 || strings.Join(sent.Flags, " ") != `\Sent \HasNoChildren` {
		t.Errorf("Sent Mail is %+v", sent)
	}
	if !drafts.OK || *drafts.Unseen != 1 || drafts.Size != nil {
		t.Errorf("Entwürfe is %+v", drafts)
	}
	if gone.OK || gone.Messages != nil || gone.Text != `[NONEXISTENT] Unknown Mailbox: "Gone" (Failure)` {
		t.Errorf("Gone is %+v", gone)
	}
	asked := strings.Join(s.sent(), "|")
	if !strings.Contains(asked, `LIST "" "*"`) || !strings.Contains(asked, `STATUS "Entw&APw-rfe" (`) || strings.Count(asked, `STATUS "INBOX"`) != 1 || strings.Contains(asked, `STATUS "[Gmail]"`) {
		t.Errorf("the server was sent %s", asked)
	}
	if len(doc.Quota) != 2 || doc.Quota[0].Resource != "STORAGE" || doc.Quota[0].Usage != 1024 || *doc.Quota[0].UsageBytes != 1048576 || *doc.Quota[0].LimitBytes != 16106127360 ||
		doc.Quota[1].Resource != "MESSAGE" || doc.Quota[1].Limit != 1000 || doc.Quota[1].LimitBytes != nil || !strings.Contains(asked, `GETQUOTAROOT "INBOX"`) {
		t.Errorf("the quota is %+v", doc.Quota)
	}
	before := s.Accepted()
	_, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{Params: map[string]string{"param_box": "x\"\r\na9 DELETE INBOX"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "request.mailboxes[2]: the value of param_box holds a control character") || s.Accepted() != before {
		t.Errorf("err=%v, connections %d to %d; want the value refused before anything is sent", err, before, s.Accepted())
	}
}

// A refused login fails the scrape, saying the account and what the server
// answered, and never the password, which the lines traced for a debug
// report do not hold either; whoever called the probe is not told the
// server's words.
func TestAnIMAPScrapeFailsOnARefusedLoginWithoutItsSecrets(t *testing.T) {
	wrong := testutil.WriteFile(t, "password", "hunter2-wrong\n")
	for name, offers := range map[string]string{"AUTHENTICATE PLAIN": "SASL-IR AUTH=PLAIN", "LOGIN": ""} {
		s := newIMAPStub(t, func(s *imapStub) { s.offers = offers })
		ctx, trace := fetch.WithRequestTrace(context.Background())
		_, err := fetch.FetchCollector(ctx, s.Addr, imapCollector(t, s, IMAPConfig{}, testutil.WithAccount("me@example.com", wrong)), fetch.RequestOverrides{}, nil)
		if err == nil || !strings.Contains(err.Error(), "refused "+name+" for me@example.com with NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)") {
			t.Fatalf("%s: err=%v, want the refusal", name, err)
		}
		if told := model.CallerText(err); strings.Contains(told, "Invalid credentials") || !strings.Contains(told, "refused "+name+" for me@example.com with NO "+model.WithheldMark) {
			t.Errorf("%s: a probe's caller is told %q", name, told)
		}
		shown := fmt.Sprint(err, trace.Requests())
		for _, secret := range []string{"hunter2", base64.StdEncoding.EncodeToString([]byte("\x00me@example.com\x00hunter2-wrong"))} {
			if strings.Contains(shown, secret) {
				t.Errorf("%s: the error or the trace holds %s: %s", name, secret, shown)
			}
		}
		if !strings.Contains(shown, name+" ") || !strings.Contains(shown, "***") {
			t.Errorf("%s: the trace does not show the command masked: %s", name, shown)
		}
		if strings.Contains(strings.Join(s.sent(), "|"), "STATUS") {
			t.Errorf("%s: the session went on after the refusal: %v", name, s.sent())
		}
	}
}

// A password is not sent over a connection that is not TLS: a server that
// offers no STARTTLS fails the scrape before the login, unless
// allow_plaintext says it has none. An imaps:// target is TLS from the
// first byte, and its connection is there for $tls. A greeting that is no
// OK, and a server that takes no login this type speaks, fail the scrape
// saying so.
func TestAnIMAPScrapeHoldsTheSessionToTLS(t *testing.T) {
	password := imapPassword(t)
	s := newIMAPStub(t, func(s *imapStub) { s.startTLS = false })
	_, err := fetch.FetchCollector(context.Background(), s.Addr, imapCollector(t, s, IMAPConfig{}, testutil.WithAccount("me@example.com", password)), fetch.RequestOverrides{}, nil)
	if sent := strings.Join(s.sent(), "|"); err == nil || !strings.Contains(err.Error(), "the account's password is not sent over a connection that is not TLS") || strings.Contains(sent, "AUTHENTICATE") || strings.Contains(sent, "LOGIN") {
		t.Errorf("err=%v, sent %v; want no login in plaintext", err, sent)
	}
	if doc := imapDoc(t, imapCollector(t, s, IMAPConfig{}, testutil.WithAccount("me@example.com", password), func(r *model.RequestConfig) { r.AllowPlaintext = true }), s.Addr, fetch.RequestOverrides{}); !doc.Authenticated || doc.TLS || len(doc.Mailboxes) != 1 {
		t.Errorf("allow_plaintext: %+v", doc)
	}

	implicit := newIMAPStub(t, func(s *imapStub) { s.startTLS = false })
	implicit.TCPStub = testutil.NewTLSTCPStub(t, func(conn net.Conn) { implicit.serve(conn, nil) })
	resp, err := fetch.FetchCollector(context.Background(), "imaps://"+implicit.Addr, imapCollector(t, implicit, IMAPConfig{}, testutil.WithAccount("me@example.com", password)), fetch.RequestOverrides{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc imapDocument
	if err := json.Unmarshal(resp.Body, &doc); err != nil || !doc.TLS || doc.StartTLS || !doc.Authenticated || resp.Trip == nil || resp.Trip.TLSConnection == nil {
		t.Errorf("imaps: %v: %s, trip %+v", err, resp.Body, resp.Trip)
	}

	busy := newIMAPStub(t, func(s *imapStub) { s.greeting = "* BYE no service for you" })
	_, err = fetch.FetchCollector(context.Background(), busy.Addr, imapCollector(t, busy, IMAPConfig{}), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), `greeted with "* BYE no service for you", not * OK`) || strings.Contains(model.CallerText(err), "no service") {
		t.Errorf("a greeting that is no OK: err=%v, the caller is told %q", err, model.CallerText(err))
	}
	disabled := newIMAPStub(t, func(s *imapStub) { s.offers = "LOGINDISABLED AUTH=GSSAPI" })
	_, err = fetch.FetchCollector(context.Background(), disabled.Addr, imapCollector(t, disabled, IMAPConfig{}, testutil.WithAccount("me@example.com", password)), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "takes no LOGIN (LOGINDISABLED) and offers no AUTH=PLAIN") {
		t.Errorf("LOGINDISABLED: err=%v", err)
	}
}

// A collector is refused at load for an account without its password, for
// mailboxes or a quota without an account, for an empty mailbox and one
// with a control character, and for more mailboxes than it may name; a
// target that is no mail server's is refused before anything is sent.
func TestIMAPConfigurationRules(t *testing.T) {
	many := make([]string, imapMaxNamed+1)
	for i := range many {
		many[i] = fmt.Sprint("box", i)
	}
	for name, tc := range map[string]struct {
		own    IMAPConfig
		change func(*model.RequestConfig)
		want   string
	}{
		"a name without a password":    {IMAPConfig{}, testutil.WithAccount("me", ""), "sets request.username without request.password_file"},
		"a password without a name":    {IMAPConfig{}, testutil.WithAccount("", "/password"), "logs in without request.username"},
		"a mechanism there is none of": {IMAPConfig{}, testutil.WithLogin("apop", nil, testutil.WithAccount("me", "/password")), `request.auth "apop" is not plain, login, cram-md5, xoauth2 or oauthbearer`},
		"xoauth2 without its source":   {IMAPConfig{}, testutil.WithLogin("xoauth2", nil, testutil.WithAccount("me", "")), "request.auth is xoauth2 without request.xoauth2"},
		"a password beside a token":    {IMAPConfig{}, testutil.WithLogin("", &model.XOAuth2Config{TokenFile: "/t"}, testutil.WithAccount("me", "/password")), "request.password_file beside xoauth2"},
		"mailboxes without an account": {IMAPConfig{Mailboxes: []string{"INBOX"}}, nil, "asks about mailboxes without an account"},
		"a quota without an account":   {IMAPConfig{Quota: true}, nil, "asks about mailboxes without an account"},
		"an empty mailbox":             {IMAPConfig{Mailboxes: []string{"INBOX", " "}}, testutil.WithAccount("me", "/password"), "request.mailboxes[1] is empty"},
		"a control character":          {IMAPConfig{Mailboxes: []string{"a\r\nb"}}, testutil.WithAccount("me", "/password"), "request.mailboxes[0] holds a control character"},
		"too many":                     {IMAPConfig{Mailboxes: many}, testutil.WithAccount("me", "/password"), "request.mailboxes has 51 entries, more than 50"},
		"a placeholder in the account": {IMAPConfig{}, testutil.WithAccount("{{param_user}}", "/password"), "has a placeholder; the account is used as it is written"},
	} {
		c := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: fetch.RequestTypeIMAP, Own: tc.own}}
		if tc.change != nil {
			tc.change(&c.Request)
		}
		if err := fetch.ValidateRequest(c); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
	}
	c := imapCollector(t, nil, IMAPConfig{})
	for target, want := range map[string]string{
		"":                       "target is required",
		"pop3://mail.example":    "an imap target is",
		"imap://mail.example/in": "an imap target is",
		"imap://me@mail.example": "has a user in it; the account is request.username",
	} {
		if err := fetch.CheckTarget(c, target, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("target %q: err=%v, want %q", target, err, want)
		}
	}
	for target, want := range map[string]string{"mail.example": "imap://mail.example:143", "imaps://mail.example": "imaps://mail.example:993", "imap://mail.example:1143": "imap://mail.example:1143"} {
		if got, err := fetch.RequestLabelFor(target, c, fetch.RequestOverrides{}); err != nil || got != want {
			t.Errorf("the label of %s is %q, %v; want %s", target, got, err, want)
		}
	}
}

// What is no IMAP server fails the scrape at once and within bounds: a
// line without end, a literal longer than a line may be, an answer under
// another tag, and responses past the response limit, which is a limit
// exceeded. A server that says BYE and closes has its reason told.
func TestAnIMAPScrapeGivesUpOnWhatIsNoIMAP(t *testing.T) {
	endless := testutil.NewTCPStub(t, func(conn net.Conn) {
		chunk := []byte(strings.Repeat("*", 4096))
		for {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	_, err := fetch.FetchCollector(ctx, endless.Addr, imapCollector(t, nil, IMAPConfig{}), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "a line of the response is longer than 65536 bytes") || time.Since(start) > 30*time.Second {
		t.Errorf("a line without end: err=%v after %s", err, time.Since(start))
	}
	answering := func(answer string) *testutil.TCPStub {
		return testutil.NewTCPStub(t, func(conn net.Conn) {
			_, _ = fmt.Fprint(conn, "* OK ready\r\n")
			_, _ = bufio.NewReader(conn).ReadString('\n')
			_, _ = fmt.Fprint(conn, answer)
			if strings.HasPrefix(answer, "* BYE") {
				return
			}
			_, _ = bufio.NewReader(conn).ReadString('\n')
		})
	}
	for name, tc := range map[string]struct{ answer, want string }{
		"a literal too long": {"* CAPABILITY {99999999}\r\n", "a line of the response is longer than 65536 bytes"},
		"another tag":        {"zz OK done\r\n", `the server answered "zz OK done", which is no IMAP response to the command`},
		"a goodbye":          {"* BYE Too many connections\r\n", `CAPABILITY: the server closed the connection; it said BYE Too many connections`},
		"an HTTP server":     {"HTTP/1.1 400 Bad Request\r\n\r\n", `which is no IMAP response to the command; is the target an IMAP server?`},
	} {
		stub := answering(tc.answer)
		if _, err := fetch.FetchCollector(ctx, stub.Addr, imapCollector(t, nil, IMAPConfig{}), fetch.RequestOverrides{}, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want %q", name, err, tc.want)
		}
	}
	large := answering(strings.Repeat("* CAPABILITY IMAP4rev1 "+strings.Repeat("X", 1000)+"\r\n", 4) + "a1 OK done\r\n")
	limited := imapCollector(t, nil, IMAPConfig{})
	limited.Limits.MaxResponseBytes = 2048
	if _, err := fetch.FetchCollector(ctx, large.Addr, limited, fetch.RequestOverrides{}, nil); !errors.Is(err, model.ErrLimitExceeded) {
		t.Errorf("responses past the limit: err=%v", err)
	}
}

// A mailbox's name is written and read in modified UTF-7, and a name that
// is not that comes through as it came, as does one with a surrogate
// without its pair. A name with U+FFFD in it reads as itself, where it read
// as it came, taken for a surrogate without its pair.
func TestIMAPMailboxNamesAreModifiedUTF7(t *testing.T) {
	for name, encoded := range map[string]string{
		"INBOX":          "INBOX",
		"Entwürfe":       "Entw&APw-rfe",
		"Q&A":            "Q&-A",
		"日本語":            "&ZeVnLIqe-",
		"~peter/mail/台北": "~peter/mail/&U,BTFw-",
		"a😀b":            "a&2D3eAA-b",
		"x\uFFFDy":       "x&,,0-y",
		"":               "",
	} {
		if got := imapEncodeName(name); got != encoded {
			t.Errorf("%q is written %q, want %q", name, got, encoded)
		}
		if got := imapDecodeName(encoded); got != name {
			t.Errorf("%q is read %q, want %q", encoded, got, name)
		}
	}
	for _, raw := range []string{"R&D", "a&!!-b", "Entwürfe", "odd&AP-x", "a&2D0-b"} {
		if got := imapDecodeName(raw); got != raw {
			t.Errorf("%q, which is not modified UTF-7, is read %q", raw, got)
		}
	}
}

// A server among the collector's denied targets is refused before it is
// connected to, and before its account's files are read:
// a missing one does not hide the refusal.
func TestAnIMAPCollectorHoldsTheTargetPolicy(t *testing.T) {
	s := newIMAPStub(t)
	c := imapCollector(t, s, IMAPConfig{}, func(r *model.RequestConfig) {
		r.Username, r.PasswordFile = "exporter", filepath.Join(t.TempDir(), "none")
		r.DeniedTargets = []string{"127.0.0.0/8"}
	})
	if _, err := fetch.FetchCollector(context.Background(), s.Addr, c, fetch.RequestOverrides{}, nil); !errors.Is(err, fetch.ErrTargetRefused) || s.Accepted() != 0 {
		t.Errorf("err=%v, %d connections; want the target refused", err, s.Accepted())
	}
}

// request.counts counts the messages of a mailbox that match a search: the
// mailbox is opened with EXAMINE, never SELECT, once for the counts that
// follow one another in it, and searched with the criteria as written,
// their placeholders filled, a clock's as IMAP writes a date and a probe's
// within the quotes it stands in. A server with ESEARCH answers the
// number, another lists the matches, which are counted; no match is 0. A
// mailbox the server does not open and a search it refuses are the
// count's answer, with what the server said, and fail nothing. Nothing is
// fetched and nothing stored.
func TestAnIMAPScrapeCountsMessagesByASearch(t *testing.T) {
	fetch.ClockNow.Set(func() time.Time { return time.Date(2026, 11, 9, 22, 30, 15, 0, time.UTC) })
	t.Cleanup(func() { fetch.ClockNow.Set(time.Now) })
	own := IMAPConfig{Counts: []IMAPCount{
		{Name: "waiting", Search: "UNANSWERED BEFORE {{date_imap:-1d}}"},
		{Name: "flagged", Search: "FLAGGED"},
		{Name: "billing", Mailbox: "{{param_box:INBOX}}", Search: `FROM "{{param_sender}}"`},
		{Name: "sent", Mailbox: "Sent Mail", Search: "ALL"},
		{Name: "unread_gone", Mailbox: "Gone", Search: "UNSEEN"},
		{Name: "gone_again", Mailbox: "Gone", Search: "ALL"},
		{Name: "odd", Search: "NOSUCHKEY"},
	}}
	for _, offersAfter := range []string{"ESEARCH", "IDLE"} {
		s := newIMAPStub(t, func(s *imapStub) { s.offersAfter = offersAfter })
		c := imapCollector(t, s, own, testutil.WithLogin("", nil, func(r *model.RequestConfig) { r.Username, r.PasswordFile = "me@example.com", imapPassword(t) }))
		doc := imapDoc(t, c, "imap://"+s.Addr, fetch.RequestOverrides{Params: map[string]string{"param_sender": "billing (ops)@example.com"}})
		var got []string
		for _, count := range doc.Counts {
			n := "null"
			if count.Count != nil {
				n = strconv.FormatInt(*count.Count, 10)
			}
			got = append(got, fmt.Sprintf("%s %s %v %s %q", count.Name, count.Mailbox, count.OK, n, count.Text))
		}
		want := []string{
			`waiting INBOX true 3 "SEARCH completed (Success)"`,
			`flagged INBOX true 0 "SEARCH completed (Success)"`,
			`billing INBOX true 1 "SEARCH completed (Success)"`,
			`sent Sent Mail true 5 "SEARCH completed (Success)"`,
			`unread_gone Gone false null "[NONEXISTENT] Unknown Mailbox: \"Gone\" (Failure)"`,
			`gone_again Gone false null "[NONEXISTENT] Unknown Mailbox: \"Gone\" (Failure)"`,
			`odd INBOX false null "Could not parse command"`,
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: counts\n got %s\nwant %s", offersAfter, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
		}
		var commands []string
		for _, line := range s.sent() {
			_, command, _ := strings.Cut(line, " ")
			verb, _, _ := strings.Cut(command, " ")
			switch verb {
			case "EXAMINE", "SEARCH":
				commands = append(commands, command)
			case "SELECT", "FETCH", "STORE", "UID", "EXPUNGE", "CLOSE":
				t.Errorf("%s: sent %q, which a count never does", offersAfter, command)
			}
		}
		search := "SEARCH "
		if offersAfter == "ESEARCH" {
			search = "SEARCH RETURN (COUNT) "
		}
		wantCommands := []string{
			`EXAMINE "INBOX"`, search + "UNANSWERED BEFORE 8-Nov-2026", search + "FLAGGED", search + `FROM "billing (ops)@example.com"`,
			`EXAMINE "Sent Mail"`, search + "ALL",
			`EXAMINE "Gone"`,
			`EXAMINE "INBOX"`, search + "NOSUCHKEY",
		}
		if !slices.Equal(commands, wantCommands) {
			t.Errorf("%s: sent\n got %q\nwant %q", offersAfter, commands, wantCommands)
		}
	}
}

// A probe's value is one quoted string of a search: one that would end the
// string fails the scrape before anything is sent of it, and a search
// that takes a probe's value outside quotes, where it could add a
// criterion, is refused when the configuration is read, as are a count
// without a name a rule can read it by, two of one name, one without a
// search, a mailbox that is a pattern, counts without an account, and
// more of them than a scrape may ask.
func TestIMAPCountsTakeNothingThatAddsACriterion(t *testing.T) {
	s := newIMAPStub(t, func(s *imapStub) { s.offersAfter = "ESEARCH" })
	account := func(r *model.RequestConfig) { r.Username, r.PasswordFile = "me@example.com", imapPassword(t) }
	c := imapCollector(t, s, IMAPConfig{Counts: []IMAPCount{{Name: "from", Search: `FROM "{{param_sender}}"`}}}, account)
	for _, value := range []string{`x" SUBJECT "secret`, `x\`, "x\r\nA9 DELETE INBOX", "é"} {
		_, err := fetch.FetchCollector(context.Background(), "imap://"+s.Addr, c, fetch.RequestOverrides{Params: map[string]string{"param_sender": value}}, nil)
		if err == nil || !strings.Contains(err.Error(), "request.counts[0].search: the value of param_sender holds") {
			t.Errorf("sender %q: %v", value, err)
		}
	}
	for _, line := range s.sent() {
		if strings.Contains(line, "SEARCH") || strings.Contains(line, "LOGIN") || strings.Contains(line, "AUTHENTICATE") {
			t.Errorf("sent %q for a value no search takes", line)
		}
	}
	many := make([]IMAPCount, imapMaxCounts+1)
	for i := range many {
		many[i] = IMAPCount{Name: fmt.Sprintf("c%d", i), Search: "ALL"}
	}
	for want, counts := range map[string][]IMAPCount{
		"{{param_sender}} is not within double quotes": {{Name: "a", Search: "FROM {{param_sender}}"}},
		`{{param_tail}} is not within double quotes`:   {{Name: "a", Search: `SUBJECT "a\\\\" {{param_tail}}`}},
		`{{param_word}} is not within double quotes`:   {{Name: "a", Search: `SUBJECT "a \"b" {{param_word}}`}},
		`request.counts[0].name "per-day" is not`:      {{Name: "per-day", Search: "ALL"}},
		`request.counts[0].name "" is not a name`:      {{Search: "ALL"}},
		`request.counts[1].name "a" names two`:         {{Name: "a", Search: "ALL"}, {Name: "a", Search: "UNSEEN"}},
		"request.counts[0].search ends in {n}":         {{Name: "a", Search: "SUBJECT {5}"}},
		"request.counts[0].search ends in {n}, which":  {{Name: "a", Search: "SINCE {{date_imap:-1d}} BODY {12+} "}},
		"request.counts[0] has no search":              {{Name: "a", Search: " "}},
		"request.counts[0].search holds a character":   {{Name: "a", Search: "SUBJECT \"é\""}},
		`request.counts[0].mailbox "Lists/*" is a`:     {{Name: "a", Mailbox: "Lists/*", Search: "ALL"}},
		"request.counts has 21 entries":                many,
	} {
		x := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: fetch.RequestTypeIMAP, Username: "me", PasswordFile: "p", Own: IMAPConfig{Counts: counts}}}
		if err := fetch.ValidateRequest(x); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	x := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: fetch.RequestTypeIMAP, Own: IMAPConfig{Counts: []IMAPCount{{Name: "a", Search: "ALL"}}}}}
	if err := fetch.ValidateRequest(x); err == nil {
		t.Error("counts without an account were accepted")
	}
	ok := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: fetch.RequestTypeIMAP, Username: "me", PasswordFile: "p", Own: IMAPConfig{Counts: []IMAPCount{{Name: "a", Search: `SINCE {{date_imap:-7d}} SUBJECT "{{param_word}}"`}}}}}
	if err := fetch.ValidateRequest(ok); err != nil {
		t.Error(err)
	}
}

// A server that answers a search by asking for more of the command waits
// for it, and would read the next command as that: the scrape fails
// there, and sends nothing more.
func TestAnIMAPScrapeEndsWhereTheServerAsksForMoreOfACommand(t *testing.T) {
	s := newIMAPStub(t, func(s *imapStub) { s.searches["INBOX: UNSEEN"] = "+" })
	c := imapCollector(t, s, IMAPConfig{Counts: []IMAPCount{{Name: "unseen", Search: "UNSEEN"}, {Name: "flagged", Search: "FLAGGED"}}}, testutil.WithAccount("me@example.com", imapPassword(t)))
	_, err := fetch.FetchCollector(context.Background(), "imap://"+s.Addr, c, fetch.RequestOverrides{}, nil)
	sent := s.sent()
	if err == nil || !strings.Contains(err.Error(), "the server asked for more of SEARCH") || !strings.HasSuffix(sent[len(sent)-1], "SEARCH UNSEEN") {
		t.Errorf("err=%v, sent %q", err, sent)
	}
}

// A server without ESEARCH lists every match on one line, which for a
// large mailbox is longer than any other answer: it is read as far as the
// response limit allows, and counted.
func TestAnIMAPSearchAnswerMayBeALongLine(t *testing.T) {
	var matches strings.Builder
	for i := 1; i <= 60000; i++ {
		fmt.Fprintf(&matches, "%d ", i)
	}
	s := newIMAPStub(t, func(s *imapStub) { s.searches["INBOX: ALL"] = matches.String() })
	c := imapCollector(t, s, IMAPConfig{Counts: []IMAPCount{{Name: "all", Search: "ALL"}}}, func(r *model.RequestConfig) { r.Username, r.PasswordFile = "me@example.com", imapPassword(t) })
	doc := imapDoc(t, c, "imap://"+s.Addr, fetch.RequestOverrides{})
	if len(doc.Counts) != 1 || doc.Counts[0].Count == nil || *doc.Counts[0].Count != 60000 {
		t.Errorf("counts: %+v", doc.Counts)
	}
	// Past what the responses may be, it is a limit exceeded, which says
	// what to do, and no line that is not IMAP.
	c.Limits.MaxResponseBytes = 8 << 10
	if _, err := fetch.FetchCollector(context.Background(), "imap://"+s.Addr, c, fetch.RequestOverrides{}, nil); !errors.Is(err, model.ErrLimitExceeded) || !strings.Contains(err.Error(), "narrow a search") {
		t.Errorf("a search's answer past the response limit: err=%v", err)
	}
}

// A token the server refuses by OAUTHBEARER is ended with the one byte its
// error asks for, and CRAM-MD5 the server does not name is not tried: the
// scrape fails saying so, and neither holds the token or the password.
func TestAnIMAPScrapeEndsARefusedOAUTHBEARER(t *testing.T) {
	stale := testutil.WriteFile(t, "stale", "ya29.stale-token\n")
	s := newIMAPStub(t, func(s *imapStub) { s.offers = "AUTH=OAUTHBEARER" })
	_, err := fetch.FetchCollector(context.Background(), s.Addr, imapCollector(t, s, IMAPConfig{}, testutil.WithLogin("oauthbearer", &model.XOAuth2Config{TokenFile: stale}, testutil.WithAccount("me@example.com", ""))), fetch.RequestOverrides{}, nil)
	sent := s.sent()
	if err == nil || !strings.Contains(err.Error(), "refused AUTHENTICATE OAUTHBEARER for me@example.com with NO [AUTHENTICATIONFAILED]") || sent[len(sent)-1] != "AQ==" || strings.Contains(err.Error(), "ya29") {
		t.Errorf("err=%v, sent %q", err, sent)
	}
	plain := newIMAPStub(t)
	_, err = fetch.FetchCollector(context.Background(), plain.Addr, imapCollector(t, plain, IMAPConfig{}, testutil.WithLogin("cram-md5", nil, testutil.WithAccount("me@example.com", imapPassword(t)))), fetch.RequestOverrides{}, nil)
	if err == nil || !strings.Contains(err.Error(), "does not offer AUTH=CRAM-MD5, which request.auth asks for") || strings.Contains(strings.Join(plain.sent(), "|"), "AUTHENTICATE") {
		t.Errorf("err=%v, sent %q", err, plain.sent())
	}
}

// A count that asks for the oldest is given when the first of its matching
// messages arrived, in seconds since the epoch: the lowest of the messages
// the search matched, by MIN where the server has ESEARCH and by the least
// of the listed numbers otherwise, asked for its INTERNALDATE and nothing
// else. It is null where nothing matches, for which nothing is fetched,
// for a count that does not ask, and where the server gives no date or
// one that is none, which fails nothing.
func TestAnIMAPCountSaysWhenItsOldestMessageArrived(t *testing.T) {
	own := IMAPConfig{Counts: []IMAPCount{
		{Name: "waiting", Search: "UNANSWERED BEFORE 8-Nov-2026", Oldest: true},
		{Name: "flagged", Search: "FLAGGED", Oldest: true},
		{Name: "billing", Search: `FROM "billing (ops)@example.com"`, Oldest: true},
		{Name: "sent", Mailbox: "Sent Mail", Search: "ALL", Oldest: true},
		{Name: "sent_count", Mailbox: "Sent Mail", Search: "ALL"},
	}}
	for _, offersAfter := range []string{"ESEARCH", "IDLE"} {
		s := newIMAPStub(t, func(s *imapStub) {
			s.offersAfter = offersAfter
			// Listed out of order, as a server may: the first is the least.
			s.searches["INBOX: UNANSWERED BEFORE 8-Nov-2026"] = "2 5 9"
			if offersAfter == "IDLE" {
				s.searches["INBOX: UNANSWERED BEFORE 8-Nov-2026"] = "9 2 5"
			}
		})
		doc := imapDoc(t, imapCollector(t, s, own, testutil.WithAccount("me@example.com", imapPassword(t))), "imap://"+s.Addr, fetch.RequestOverrides{})
		var got []string
		for _, count := range doc.Counts {
			at := "null"
			if count.OldestTimestamp != nil {
				at = time.Unix(*count.OldestTimestamp, 0).UTC().Format(time.RFC3339)
			}
			got = append(got, fmt.Sprintf("%s %d %s", count.Name, *count.Count, at))
		}
		want := []string{"waiting 3 2026-11-07T20:30:15Z", "flagged 0 null", "billing 1 null", "sent 5 2026-10-01T00:00:00Z", "sent_count 5 null"}
		if !slices.Equal(got, want) {
			t.Errorf("%s: counts %q, want %q", offersAfter, got, want)
		}
		var fetched []string
		for _, line := range s.sent() {
			if _, command, _ := strings.Cut(line, " "); strings.HasPrefix(command, "FETCH") {
				fetched = append(fetched, command)
			}
		}
		if want := []string{"FETCH 2 (INTERNALDATE)", "FETCH 4 (INTERNALDATE)", "FETCH 1 (INTERNALDATE)"}; !slices.Equal(fetched, want) {
			t.Errorf("%s: fetched %q, want %q", offersAfter, fetched, want)
		}
	}
}

// A server that answers no LOGOUT holds the scrape, whose document is
// complete, for about a second, not to its deadline.
func TestAnIMAPServerThatDoesNotAnswerLOGOUTHoldsNoScrape(t *testing.T) {
	s := newIMAPStub(t, func(s *imapStub) { s.silent = true })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	resp, err := fetch.FetchCollector(ctx, s.Addr, imapCollector(t, s, IMAPConfig{}), fetch.RequestOverrides{}, nil)
	if err != nil || !strings.Contains(string(resp.Body), `"starttls":true`) || time.Since(start) > 30*time.Second {
		t.Fatalf("%v, %+v after %s", err, resp, time.Since(start))
	}
}
