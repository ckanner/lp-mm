package authn

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/domain/identity"
)

func TestTokenIsolation(t *testing.T) {
	tk := Issue()
	token := tk.Cookie()
	v, e := Parse(token)
	if e != nil || len(token) != 43 || !v.Matches(tk.CSRF()) || v.Matches(token) || v.Matches(Issue().CSRF()) || len(tk.Digest()) != sha256.Size ||
		fmt.Sprintf("%v %#v", v, v) != "[session] [session]" {
		t.Fatal("session isolation")
	}
	for _, b := range []string{"", token + "=", strings.Repeat("+", 43), token[:42] + "z"} {
		if _, e = Parse(b); !errors.Is(e, identity.ErrLogin) {
			t.Fatal("invalid token")
		}
	}
}

type attempts struct{ at, fail int }

func (a *attempts) next() error {
	a.at++
	if a.at == a.fail {
		return io.EOF
	}
	return nil
}
func (a *attempts) Challenge(context.Context, identity.Request, string, identity.Rules) (Challenge, error) {
	return Challenge{Revision: 2, Step: 23}, a.next()
}
func (a *attempts) Verify(org, user, pw, otp string, _ identity.Credential, step int64) (int64, error) {
	if org != "org" || user != "alice" || pw != "pass" || otp != "012345" || step != 23 {
		return 0, identity.ErrDenied
	}
	return 22, a.next()
}
func (a *attempts) Establish(_ context.Context, _ identity.Request, _ string, _ identity.Rules, p Proof) (identity.Session, error) {
	if p.Step != 22 || p.Revision != 2 || len(p.Digest) != 32 {
		return identity.Session{}, identity.ErrDenied
	}
	return identity.Session{Revision: 2}, a.next()
}
func TestAdmissionOrder(t *testing.T) {
	req := identity.Request{Surface: identity.Platform, Organization: "org", Address: "127.0.0.1", RequestID: "req"}
	r := identity.Rules{Failures: 3, LoginPerMinute: 10, UserPerSecond: 10, ClientPerSecond: 100, Idle: time.Minute, Absolute: time.Hour}
	for fail := range 4 {
		a := &attempts{fail: fail}
		s := Service{a, a, r}
		if _, e := s.Login(t.Context(), req, "alice", "pass", "12345a"); !errors.Is(e, identity.ErrInvalid) || a.at != 0 {
			t.Fatal(e)
		}
		ticket, err := s.Login(t.Context(), req, "alice", "pass", "012345")
		if fail == 0 {
			if err != nil || ticket.Revision != 2 || ticket.Cookie() == "" || a.at != 3 {
				t.Fatal(err)
			}
		} else if !errors.Is(err, io.EOF) || ticket.Cookie() != "" || a.at != fail {
			t.Fatal("partial ticket", err)
		}
	}
}
