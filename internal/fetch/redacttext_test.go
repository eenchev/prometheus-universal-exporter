package fetch

import (
	"strings"
	"testing"
)

// Text the exporter did not write is masked whatever way it writes a
// credential: a quoted value to its closing quote, a list, a header with its
// scheme and parameters, and a login page's form filled in with what was sent.
func TestRedactTextMasksTheWholeCredential(t *testing.T) {
	const cut = "SECRET"
	for text, want := range map[string]string{
		`{"password":"hunter 2 SECRET"}`:                                                               `{"password":"<redacted>"}`,
		`{"password":"ab&c;d,e}SECRET","user":"bob"}`:                                                  `{"password":"<redacted>","user":"bob"}`,
		`{"password":"a\"b SECRET","user":"bob"}`:                                                      `{"password":"<redacted>","user":"bob"}`,
		`{"password":"a\\","user":"bob"}`:                                                              `{"password":"<redacted>","user":"bob"}`,
		`{\"password\":\"a SECRET\",\"user\":\"bob\"}`:                                                 `{\"password\":\"<redacted>\",\"user\":\"bob\"}`,
		`{\"password\":\"a\\\"b SECRET\",\"user\":\"bob\"}`:                                            `{\"password\":\"<redacted>\",\"user\":\"bob\"}`,
		`{\"password\":\"a\\\\\",\"user\":\"bob\"}`:                                                    `{\"password\":\"<redacted>\",\"user\":\"bob\"}`,
		`{"error":"no","password":"cut SECRET`:                                                         `{"error":"no","password":"<redacted>`,
		"password='cut SECRET\nnext line":                                                              "password='<redacted>\nnext line",
		`{"tokens":["SECRET","a]SECRET"],"user":"bob"}`:                                                `{"tokens":<redacted>,"user":"bob"}`,
		`{"tokens":["SECRET`:                                                                           `{"tokens":<redacted>`,
		`{"tokens":[],"user":"bob"}`:                                                                   `{"tokens":[],"user":"bob"}`,
		`{"credentials":{"user":"bob","token":"SECRET"}}`:                                              `{"credentials":{"user":"bob","token":"<redacted>"}}`,
		`{"keys":[{"id":1,"secret":"SECRET"}]}`:                                                        `{"keys":[{"id":1,"secret":"<redacted>"}]}`,
		`Authorization: Negotiate SECRET was refused`:                                                  `Authorization: <redacted> was refused`,
		`Authorization: Digest username="bob", nonce="a", response="SECRET" refused`:                   `Authorization: <redacted> <redacted> refused`,
		`"Authorization": ["Token SECRET"]`:                                                            `"Authorization": <redacted>`,
		`Cookie: theme=x; connect=SECRET`:                                                              `Cookie: <redacted>`,
		`'password' => 'SECRET'`:                                                                       `'password' => '<redacted>'`,
		`/login?next=%2Fcb%3Faccess_token%3DSECRET`:                                                    `/login?next=%2Fcb%3Faccess_token%3D<redacted>`,
		`<input name="password" value="SECRET x"> no`:                                                  `<input name="password" value="<redacted>"> no`,
		`<INPUT type=password value=SECRET name=f3>`:                                                   `<INPUT type=password value="<redacted>" name=f3>`,
		`<input value='SECRET' type="hidden" id="csrf_token"`:                                          `<input value="<redacted>" type="hidden" id="csrf_token"`,
		`<input name="user" value="bob">`:                                                              `<input name="user" value="bob">`,
		`{&quot;password&quot;:&quot;a \&quot;b\&quot; SECRET&quot;,&quot;user&quot;:&quot;bob&quot;}`: `{&quot;password&quot;:&quot;<redacted>&quot;,&quot;user&quot;:&quot;bob&quot;}`,
		`{&#x27;X-Api-Key&#x27;: &#x27;one SECRET`:                                                     `{&#x27;X-Api-Key&#x27;: &#x27;<redacted>`,
		`the password is wrong, try again`:                                                             `the password is wrong, try again`,
	} {
		got := RedactText(text)
		if got != want {
			t.Errorf("RedactText(%s)\n got %s\nwant %s", text, got, want)
		}
		if strings.Contains(got, cut) {
			t.Errorf("RedactText(%s) shows the secret: %s", text, got)
		}
	}
}
