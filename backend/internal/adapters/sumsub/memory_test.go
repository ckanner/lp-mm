package sumsub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"runtime/debug"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// limits are those of the released process: what the runtime aims at, and where the
// kernel ends it.
func limits(t *testing.T) (soft, hard int64) {
	t.Helper()
	job, err := os.ReadFile("../../../../deploy/seoul/nomad/lpmm.nomad.hcl")
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`(?s)\["wallet-channels"\] : name => \{[^}]*GOMEMLIMIT = "(\d+)MiB" \}\n +memory = (\d+)\n`).FindSubmatch(job)
	if found == nil {
		t.Fatal("the process has no limit of its own")
	}
	soft, _ = strconv.ParseInt(string(found[1]), 10, 64)
	hard, _ = strconv.ParseInt(string(found[2]), 10, 64)
	return soft << 20, hard << 20
}

// The largest documents go out one after the other, while the memory that is in use
// stays below three quarters of the limit, as it has to for the other processes.
func TestMemory(t *testing.T) {
	soft, hard := limits(t)
	if soft > hard*3/4 {
		t.Fatal("the runtime may use more than it should", soft, hard)
	}
	a, o := open(t, nil)
	var sent int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/info/idDoc") {
			o.ServeHTTP(w, r)
			return
		}
		n, _ := io.Copy(io.Discard, r.Body)
		sent += n // One request at a time.
		o.answer(w, 200, "{}")
	}))
	defer server.Close()
	a.base = server.URL

	document := bytes.Repeat([]byte{7}, 5<<20)
	name := fmt.Sprintf("%x", sha256.Sum256(document))
	before := debug.SetMemoryLimit(soft)
	defer debug.SetMemoryLimit(before)
	debug.FreeOSMemory()
	over, peak := make(chan struct{}), make(chan uint64)
	go func() {
		now := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
		var most uint64
		for {
			metrics.Read(now)
			most = max(most, now[0].Value.Uint64()-now[1].Value.Uint64())
			select {
			case <-over:
				peak <- most
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	const applications = 12
	for i := range applications {
		in := submission()
		in.RequestID, in.ApplicationID = fmt.Sprintf("M%d:1", i), fmt.Sprintf("M%d", i)
		for d := range in.Documents {
			in.Documents[d].SHA256 = name
		}
		// The store reads it as it comes, and then it is opened into a second copy.
		in.Open = func(context.Context, string) ([]byte, error) {
			sealed, err := io.ReadAll(bytes.NewReader(document))
			return slices.Clone(sealed), err
		}
		if out, err := a.SubmitApplication(t.Context(), in); err != nil || !out.Filed {
			t.Fatal(i, out, err)
		}
	}
	close(over)
	if most := <-peak; most > uint64(hard)*3/4 {
		t.Errorf("%d MiB in use of %d", most>>20, hard>>20)
	} else {
		t.Logf("%d MiB in use of %d, %d MiB sent", most>>20, hard>>20, sent>>20)
	}
	if sent < applications*3*5<<20 {
		t.Error("too little was sent to tell", sent)
	}
}
