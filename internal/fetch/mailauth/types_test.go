package mailauth_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/eenchev/prometheus-universal-exporter/internal/fetch"
	_ "github.com/eenchev/prometheus-universal-exporter/internal/fetch/imap"
	_ "github.com/eenchev/prometheus-universal-exporter/internal/fetch/pop3"
	_ "github.com/eenchev/prometheus-universal-exporter/internal/fetch/smtp"
	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// The types that log in with xoauth2, smtp, imap and pop3, are imported, so
// each registers itself.

// A static target's own password_file is refused when its collector logs
// in with xoauth2, which would read the file and send the collector's
// token for the target's account; with a password login it is the
// target's account, as before.
func TestATargetOfAnXOAuth2CollectorNamesNoPasswordOfItsOwn(t *testing.T) {
	for _, typ := range fetch.BuiltRequestTypes() {
		rt := fetch.RequestTypes[typ]
		if !slices.Contains(rt.Fields, "xoauth2") {
			continue
		}
		target := &model.StaticTarget{Name: "other", Request: model.TargetRequestConfig{Username: "other@example.com", PasswordFile: "/password"}}
		withToken := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: typ, Username: "me@example.com", XOAuth2: &model.XOAuth2Config{TokenFile: "/token"}}}
		withPassword := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: typ, Username: "me@example.com", PasswordFile: "/password"}}
		for _, c := range []*model.Collector{withToken, withPassword} {
			if err := fetch.ValidateRequest(c); err != nil {
				t.Fatal(err)
			}
		}
		if err := fetch.CheckTargetRequest(target, withToken); err == nil || !strings.Contains(err.Error(), `target "other": request.password_file is set, but collector "mail" logs in with xoauth2`) {
			t.Errorf("%s: err=%v, want the target's password_file refused", typ, err)
		}
		if err := fetch.CheckTargetRequest(target, withPassword); err != nil {
			t.Errorf("%s: a target's account under a password login: %v", typ, err)
		}
	}
}

// A static target of a collector that logs in with a token names its own
// mailbox with request.username alone, and a scrape of it logs in to that
// mailbox with the collector's token; under a password login a username
// without its own password_file changes nothing, as before.
func TestATargetOfATokenCollectorNamesItsMailbox(t *testing.T) {
	for _, typ := range fetch.BuiltRequestTypes() {
		if !slices.Contains(fetch.RequestTypes[typ].Fields, "xoauth2") {
			continue
		}
		target := &model.StaticTarget{Name: "other", Request: model.TargetRequestConfig{Username: "other@example.com"}}
		withToken := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: typ, Username: "me@example.com", XOAuth2: &model.XOAuth2Config{TokenFile: "/token"}}}
		withPassword := &model.Collector{Name: "mail", Request: model.RequestConfig{Type: typ, Username: "me@example.com", PasswordFile: "/password"}}
		for _, c := range []*model.Collector{withToken, withPassword} {
			if err := fetch.ValidateRequest(c); err != nil {
				t.Fatal(err)
			}
			if err := fetch.CheckTargetRequest(target, c); err != nil {
				t.Errorf("%s: a target that names its mailbox: %v", typ, err)
			}
		}
		overrides := fetch.RequestOverrides{Username: "other@example.com"}
		if got := fetch.WithTargetAccount(withToken, overrides); got.Request.Username != "other@example.com" || withToken.Request.Username != "me@example.com" {
			t.Errorf("%s: a scrape of the target logs in to %q, and the collector is left with %q", typ, got.Request.Username, withToken.Request.Username)
		}
		if got := fetch.WithTargetAccount(withPassword, overrides); got.Request.Username != "me@example.com" {
			t.Errorf("%s: under a password login the target's name alone logs in to %q", typ, got.Request.Username)
		}
	}
}

// Every type that takes xoauth2 follows the configuration in force and
// forgets the tokens at shutdown.
func TestEveryTypeWithATokenFollowsTheConfiguration(t *testing.T) {
	for _, typ := range fetch.BuiltRequestTypes() {
		if rt := fetch.RequestTypes[typ]; slices.Contains(rt.Fields, "xoauth2") && (rt.Follow == nil || rt.CloseConnections == nil) {
			t.Errorf("%s takes xoauth2 and drops no tokens at a reload or at shutdown", typ)
		}
	}
}
