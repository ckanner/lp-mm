package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/ckanner/lp-mm/backend/internal/app/authn"
	"github.com/ckanner/lp-mm/backend/internal/app/kyc"
	auth "github.com/ckanner/lp-mm/backend/internal/app/walletauth"
	id "github.com/ckanner/lp-mm/backend/internal/domain/identity"
	"github.com/ckanner/lp-mm/backend/internal/gen/wallet"
)

func (k *clerk) Expects(who kyc.Customer, in kyc.Upload) error {
	k.filler, k.sent = who, in
	return k.unfit
}

func (k *clerk) Upload(ctx context.Context, who kyc.Customer, in kyc.Upload) (kyc.Paper, error) {
	k.filler, k.sent = who, in
	if until, limited := ctx.Deadline(); !limited || time.Until(until) > uploadTotal {
		return kyc.Paper{}, errors.New("nobody waits for ever")
	}
	return k.paper, k.note("upload", auth.Origin{})
}

func (k *clerk) DropPaper(_ context.Context, who kyc.Customer, id string) error {
	k.filler, k.sent = who, kyc.Upload{ID: id}
	return k.note("drop", auth.Origin{})
}

// crowd is a clerk who knows several customers.
type crowd struct {
	*clerk
	customers []authn.Ticket
}

func (k crowd) Read(_ context.Context, t authn.Ticket) (auth.Session, error) {
	for i, known := range k.customers {
		if bytes.Equal(t.Digest(), known.Digest()) {
			s := k.session()
			s.UID = "U" + strconv.Itoa(i)
			return s, nil
		}
	}
	return auth.Session{}, auth.ErrUnauthenticated
}

// The customers of a crowd come at the same time, so nothing is written down.
func (crowd) Expects(kyc.Customer, kyc.Upload) error { return nil }

func (crowd) Upload(_ context.Context, _ kyc.Customer, in kyc.Upload) (kyc.Paper, error) {
	return kyc.Paper{ID: in.ID, Size: uint32(len(in.Body))}, nil
}

func TestWalletUpload(t *testing.T) {
	c := counterFor(t, browserFor(id.Wallet), newClerk())
	k := c.clerk
	k.paper = kyc.Paper{Document: kyc.Document{Slot: "ownerId", Owner: ownerNo}, ID: "A1", MediaType: "image/png", SHA256: "ab", Status: "QUARANTINED", Size: 7, SentAt: walletNow}
	h := CustomerWallet(inertListener{})
	if err := c.Bind(h); err != nil {
		t.Fatal(err)
	}
	const image = "image/png"
	send := func(method, path, body string, headers ...string) answer {
		k.calls, k.sent = nil, kyc.Upload{}
		all := append([]string{"Cookie", c.cookie() + "=" + k.live.Cookie(), "X-CSRF-Token", k.live.CSRF(), "Content-Type", image}, headers...)
		got := browserCall(h, c.Browser, method, path, body, all...)
		return answer{status: got.Code, body: got.Body.String()}
	}
	const paper, proof = "/wallet/v1/kyc/attachments/A1", "/wallet/v1/recovery/attachments/A1"
	who := kyc.Customer{UID: "U1", Revision: 3, Verified: true}
	want := &wallet.KycAttachment{AttachmentId: "A1", Slot: "ownerId", OwnerId: ownerNo, MediaType: image, Size: 7, Sha256: "ab", ScanStatus: "QUARANTINED", UploadedAt: "2026-01-02T03:04:05.678Z"}
	for path, in := range map[string]kyc.Upload{
		paper + "?slot=ownerId&ownerId=" + ownerNo: {Document: kyc.Document{Slot: "ownerId", Owner: ownerNo}},
		paper + "?slot=passport":                   {Document: kyc.Document{Slot: "passport"}},
		paper:                                      {},
		proof + "?slot=recoveryIdentity":           {Document: kyc.Document{Slot: "recoveryIdentity"}, Proof: true},
	} {
		got := send("PUT", path, "a file")
		var seen wallet.KycAttachment
		if err := protojson.Unmarshal([]byte(got.body), &seen); err != nil || got.status != 200 || !proto.Equal(&seen, want) {
			t.Error(path, got, err)
		}
		if k.filler != who || k.sent.Document != in.Document || k.sent.Proof != in.Proof || k.sent.ID != "A1" || k.sent.MediaType != image || string(k.sent.Body) != "a file" {
			t.Error("another document arrived", path)
		}
	}
	for _, query := range []string{"slot=a&slot=b", "ownerId=a&ownerId=b", "slot=", "slot=a&ownerId=", "slot=a&name=scan.png", "slot=%zz", "slot=a;ownerId=b"} {
		c.expect(query, send("PUT", paper+"?"+query, "a file"), 400, "INVALID_REQUEST")
		if len(k.calls) != 0 || k.sent.ID != "" {
			t.Error("asked for", query)
		}
	}
	// A parameter that the contract gains later is not taken for the owner.
	if d, err := purpose("slot=passport&page=2", []string{"slot", "ownerId", "page"}); err != auth.ErrInvalid {
		t.Error("an unknown parameter", d, err)
	}
	// The proof of a recovery describes nobody else, so that route takes no owner.
	c.expect("owner of a proof", send("PUT", proof+"?slot=recoveryIdentity&ownerId="+ownerNo, "a file"), 400, "INVALID_REQUEST")
	// Neither a session of a recovery nor a stranger gets further than the headers.
	k.scope = "RECOVERY"
	c.expect("recovery on the application", send("PUT", paper+"?slot=passport", "a file"), 403, "FORBIDDEN")
	if got := send("PUT", proof+"?slot=recoveryIdentity", "a file"); got.status != 200 || !k.sent.Proof {
		t.Error("proof", got)
	}
	k.scope = "FULL"
	c.expect("stranger", send("PUT", paper+"?slot=passport", "a file", "Cookie", "-"), 401, "UNAUTHENTICATED")
	c.expect("another page", send("PUT", paper+"?slot=passport", "a file", "X-CSRF-Token", "-"), 403, "FORBIDDEN")
	k.unfit = kyc.Refusal{Code: "RATE_LIMITED"}
	if c.expect("unfit", send("PUT", paper+"?slot=passport", "a file"), 429, "RATE_LIMITED"); len(k.calls) != 0 {
		t.Error("uploaded what does not fit")
	}
	k.unfit, k.err = nil, auth.Limited(walletNow)
	c.expect("refused", send("PUT", paper+"?slot=passport", "a file"), 429, "RATE_LIMITED 2026-01-02T03:04:05.678Z")
	k.err = errors.New("private")
	c.expect("unknown", send("PUT", paper+"?slot=passport", "a file"), 503, "RESULT_UNKNOWN")
	k.err = nil

	if got := send("DELETE", paper, ""); got != (answer{status: 204}) || !slices.Equal(k.calls, []string{"drop"}) || k.sent.ID != "A1" || k.filler != who {
		t.Error("dropped", got, k.calls)
	}
	k.err = auth.ErrConflict
	if got := send("DELETE", paper, ""); got.status == 204 {
		t.Error("refusal lost", got)
	}
}

func TestSource(t *testing.T) {
	for address, want := range map[string]string{
		"192.0.2.1": "192.0.2.1", "::ffff:192.0.2.1": "::ffff:192.0.2.1", "2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "2001:db8:1:2::9": "2001:db8:1:2::/64",
		"2001:db8:1:3::9": "2001:db8:1:3::/64", "fe80::1%en0": "fe80::/64", "pipe": "pipe",
	} {
		if got := source(address); got != want {
			t.Error(address, got)
		}
	}
}

const some, whole = 9000, 5 << 20

var filling = strings.Repeat("a", whole)

// visitors send attachments, each over a connection of its own.
type visitors struct {
	t    *testing.T
	k    crowd
	dial func(string) net.Conn
	open []net.Conn
}

func (v *visitors) call(from, request string) net.Conn {
	conn := v.dial(from)
	v.open = append(v.open, conn)
	go func() { _, _ = io.WriteString(conn, request) }()
	return conn
}

// upload sends the headers and the start of a file.
func (v *visitors) upload(customer int, from string, size int) net.Conn {
	path := []string{"/wallet/v1/recovery/attachments/item-1", "/wallet/v1/kyc/attachments/item-1"}[customer%2]
	who := authn.Issue()
	if customer < len(v.k.customers) {
		who = v.k.customers[customer]
	}
	return v.call(from, head("PUT", path, "wallet.localhost:4166", "Content-Length: "+strconv.Itoa(size), "Content-Type: image/png",
		"Cookie: __Host-lpmm-wallet="+who.Cookie(), "X-CSRF-Token: "+who.CSRF())+filling[:some])
}

// waits tells whether the server goes on reading.
func (v *visitors) waits(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(time.Millisecond))
	n, err := conn.Read(make([]byte, 1))
	_ = conn.SetReadDeadline(time.Time{})
	return n == 0 && errors.Is(err, os.ErrDeadlineExceeded)
}

func (v *visitors) answer(in io.Reader) *http.Response {
	v.t.Helper()
	res, err := http.ReadResponse(bufio.NewReader(in), nil)
	if err != nil {
		v.t.Fatal(err)
	}
	return res
}

func (v *visitors) refused(name string, conn net.Conn, status int, retry string) {
	v.t.Helper()
	start := time.Now()
	all, answered, err := told(conn)
	if err != nil || answered != start || time.Since(start) != parting {
		v.t.Fatal(name, "waited or kept its connection", err, answered.Sub(start), time.Since(start))
	}
	if res := v.answer(bytes.NewReader(all)); res.StatusCode != status || res.Header.Get("Retry-After") != retry || !res.Close {
		v.t.Fatal(name, res.StatusCode, res.Header)
	}
}

func visiting(t *testing.T, use func(*visitors)) {
	t.Helper()
	k := crowd{clerk: newClerk()}
	for range 8 {
		k.customers = append(k.customers, authn.Issue())
	}
	w := counterFor(t, browserFor(id.Wallet), k.clerk).Wallet
	w.Accounts, w.Applications = k, k
	servingWallet(t, w, func(t *testing.T, dial func(string) net.Conn) {
		v := &visitors{t: t, k: k, dial: dial}
		defer func() {
			for _, conn := range v.open {
				_ = conn.Close()
			}
		}()
		use(v)
	})
}

// Attachments share a few slots, taken before the body is read. Every way a
// request can end gives its slot back, and nothing else waits for one.
func TestWalletUploadSlots(t *testing.T) {
	const own = "wallet.localhost:4166"
	for name, end := range map[string]func(v *visitors, conn net.Conn){
		"answered": func(v *visitors, conn net.Conn) {
			go func() { _, _ = io.WriteString(conn, filling[some:]) }()
			if res := v.answer(conn); res.StatusCode != 200 || res.Close {
				v.t.Fatal(res.StatusCode, res.Header)
			}
		},
		"stalled": func(v *visitors, conn net.Conn) {
			if res := v.answer(conn); res.StatusCode != 408 {
				v.t.Fatal(res.StatusCode)
			}
		},
		"disconnected": func(_ *visitors, conn net.Conn) { _ = conn.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			visiting(t, func(v *visitors) {
				from := []string{"192.0.2.1", "192.0.2.1", "2001:db8:1:2::1", "2001:db8:1:2::2"}
				var held []net.Conn
				fill := func() {
					held = nil
					for i := range from {
						conn := v.upload(i, from[i], whole)
						if !v.waits(conn) {
							v.t.Fatal("not admitted", i)
						}
						held = append(held, conn)
					}
				}
				fill()
				for i := range 2 {
					v.refused("fifth", v.upload(4+i, "192.0.2.9", whole), 503, "10")
				}
				v.refused("too large", v.upload(4, "192.0.2.9", whole+1), 503, "")
				v.refused("stranger", v.upload(99, "192.0.2.9", whole), 401, "")
				if res := v.answer(v.call("192.0.2.1", head("GET", "/wallet/healthz", own))); res.StatusCode != 200 {
					v.t.Fatal("ordinary request", res.StatusCode)
				}
				// One lost slot would refuse the last of the next four.
				for range 2 {
					for _, conn := range held {
						end(v, conn)
						_ = conn.Close()
					}
					synctest.Wait()
					fill()
				}
			})
		})
	}
}

// Whoever sends slowly, from one place or as one customer, leaves room for the
// others. The slots come back when the time is over.
func TestWalletUploadShares(t *testing.T) {
	visiting(t, func(v *visitors) {
		start := time.Now()
		slow := []net.Conn{v.upload(0, "2001:db8:1:2::1", whole), v.upload(1, "2001:db8:1:2:ffff::1", whole)}
		for _, conn := range slow {
			if !v.waits(conn) {
				t.Fatal("not admitted")
			}
		}
		v.refused("third of one network", v.upload(2, "2001:db8:1:2::3", whole), 503, "10")
		v.refused("second of one customer", v.upload(0, "192.0.2.7", whole), 503, "10")
		other := v.upload(3, "2001:db8:1:3::1", whole)
		if !v.waits(other) { // or the rest may overtake the headers
			t.Fatal("another network not admitted")
		}
		go func() { _, _ = io.WriteString(other, filling[some:]) }()
		if res := v.answer(other); res.StatusCode != 200 {
			t.Fatal("another network", res.StatusCode)
		}
		// Bytes that trickle in do not prolong anything.
		for range 18 {
			time.Sleep(time.Second)
			_, _ = io.WriteString(slow[0], "a")
		}
		for _, conn := range slow {
			if res := v.answer(conn); res.StatusCode != 408 {
				t.Fatal(res.StatusCode)
			}
		}
		if spent := time.Since(start).Round(time.Second); spent != uploadRead {
			t.Error("held for", spent)
		}
		if conn := v.upload(2, "2001:db8:1:2::3", whole); !v.waits(conn) {
			t.Error("no slot came back")
		}
	})
}

// An unannounced file is received to one byte beyond the limit.
func TestWalletChunkedUpload(t *testing.T) {
	for size, want := range map[int]string{whole: "5242880", whole + 1: "ATTACHMENT_TOO_LARGE"} {
		visiting(t, func(v *visitors) {
			who := v.k.customers[0]
			conn := v.call("192.0.2.1", head("PUT", "/wallet/v1/kyc/attachments/item-1", "wallet.localhost:4166", "Transfer-Encoding: chunked", "Content-Type: image/png",
				"Cookie: __Host-lpmm-wallet="+who.Cookie(), "X-CSRF-Token: "+who.CSRF())+strconv.FormatInt(int64(size), 16)+"\r\n"+(filling + "a")[:size]+"\r\n0\r\n\r\n")
			res := v.answer(conn)
			body, err := io.ReadAll(res.Body)
			if err != nil || !strings.Contains(string(body), want) {
				t.Error(size, res.StatusCode, string(body), err)
			}
		})
	}
}
