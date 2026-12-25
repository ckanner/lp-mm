package kyc

import (
	"strings"
	"testing"
	"time"

	"github.com/ckanner/lp-mm/backend/internal/app/inbox"
)

func TestChannel(t *testing.T) {
	good := Channel{Provider: "sim", Environment: "sandbox", Level: strings.Repeat("级", 512), Types: []string{Individual, Business}, Lease: time.Second}
	live := good
	live.Environment = "production"
	if !good.Valid() || !live.Valid() {
		t.Error("refused")
	}
	for name, change := range map[string]func(*Channel){"no level": func(c *Channel) { c.Level = "" }, "long level": func(c *Channel) { c.Level += "x" }, "level with a line": func(c *Channel) { c.Level = "a\nb" },
		"level with a mark": func(c *Channel) { c.Level = "a\x7f" }, "broken level": func(c *Channel) { c.Level = "a\xff" }, "no provider": func(c *Channel) { c.Provider = "" }, "no place": func(c *Channel) { c.Environment = "" }, "another place": func(c *Channel) { c.Environment = "test" },
		"nobody": func(c *Channel) { c.Types = nil }, "somebody else": func(c *Channel) { c.Types = []string{Individual, "OTHER"} }, "no time": func(c *Channel) { c.Lease = time.Second - 1 }} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
}

func TestPace(t *testing.T) {
	for since, want := range map[time.Duration]time.Duration{0: 30 * time.Second, 10*time.Minute - 1: 30 * time.Second, 10 * time.Minute: 5 * time.Minute, 24*time.Hour - 1: 5 * time.Minute, 24 * time.Hour: time.Hour} {
		if got := Pace(since); got != want {
			t.Error(since, got)
		}
	}
}

func TestEndless(t *testing.T) {
	for search, want := range map[int32]bool{0: false, 1: false, MostSearches: false, MostSearches + 1: true, MostSearches + 2: false, 2 * MostSearches: false, 2*MostSearches + 1: true} {
		if Endless(search) != want {
			t.Error(search)
		}
	}
}

func TestSettle(t *testing.T) {
	const late = settled
	sending, unknown := Step{Status: "SENDING", Tries: 1}, Step{Status: "UNKNOWN", Tries: 1, Since: late}
	with := func(s Step, change func(*Step)) Step {
		change(&s)
		return s
	}
	named := func(s *Step) { s.Reference = "V1" }
	disputed := func(s *Step) { s.Code = Divergent }
	heard := func(s *Step) { s.Heard, s.Asked = true, 3*time.Second }
	soon := inbox.Gap - 3*time.Second
	for name, c := range map[string]struct {
		at   Step
		in   Result
		want Plan
	}{
		"filed":                       {sending, Result{Answer: Filed, Reference: "V1"}, Plan{Status: "DONE", Wait: 30 * time.Second}},
		"filed under a known number":  {with(unknown, named), Result{Answer: Filed}, Plan{Status: "DONE", Wait: 30 * time.Second}},
		"filed under the same number": {with(sending, named), Result{Answer: Filed, Reference: "V1"}, Plan{Status: "DONE", Wait: 30 * time.Second}},
		"filed in a dispute":          {with(unknown, disputed), Result{Answer: Filed, Reference: "V1"}, Plan{Status: "DONE", Code: Divergent}},
		"unclear":                     {sending, Result{Answer: Unclear, Code: "TIMEOUT"}, Plan{Status: "UNKNOWN", Code: "TIMEOUT", Wait: 30 * time.Second}},
		"unclear for an hour":         {with(unknown, func(s *Step) { s.Since = time.Hour }), Result{Answer: Unclear, Code: "TIMEOUT"}, Plan{Status: "UNKNOWN", Code: "TIMEOUT", Wait: 5 * time.Minute}},
		"unclear in a dispute":        {with(sending, disputed), Result{Answer: Unclear, Code: "TIMEOUT"}, Plan{Status: "UNKNOWN", Code: Divergent, Wait: 30 * time.Second}},
		"refused":                     {sending, Result{Answer: Refused, Code: "BAD"}, Plan{Status: "FAILED", Code: "BAD"}},
		"refused in a dispute":        {with(sending, disputed), Result{Answer: Refused, Code: "BAD"}, Plan{Status: "FAILED", Code: Divergent}},
		"postponed":                   {sending, Result{Answer: Postponed, Code: "BUSY"}, Plan{Status: "FAILED", Code: "BUSY", Wait: time.Minute, Resend: true}},
		"postponed again":             {with(sending, func(s *Step) { s.Tries = 4 }), Result{Answer: Postponed, Code: "BUSY"}, Plan{Status: "FAILED", Code: "BUSY", Wait: 8 * time.Minute, Resend: true}},
		"postponed for the last time": {with(sending, func(s *Step) { s.Tries = 5 }), Result{Answer: Postponed, Code: "BUSY"}, Plan{Status: "FAILED", Code: "BUSY"}},
		"postponed in a dispute":      {with(sending, disputed), Result{Answer: Postponed, Code: "BUSY"}, Plan{Status: "FAILED", Code: Divergent}},
		"halted":                      {sending, Result{Answer: Halted, Code: "BUSY"}, Plan{Status: "FAILED", Code: "BUSY", Wait: time.Minute, Resend: true, Forgive: true}},
		"halted however often":        {with(sending, func(s *Step) { s.Tries = 5 }), Result{Answer: Halted, Code: "BUSY"}, Plan{Status: "FAILED", Code: "BUSY", Wait: time.Minute, Resend: true, Forgive: true}},
		"halted in a dispute":         {with(sending, disputed), Result{Answer: Halted, Code: "BUSY"}, Plan{Status: "FAILED", Code: Divergent}},
		"sent for another level":      {sending, Result{Answer: Mismatched, Code: LevelChanged}, Plan{Status: "FAILED", Code: Divergent}},
		"found at another level":      {with(unknown, named), Result{Answer: Mismatched, Code: LevelChanged}, Plan{Status: "FAILED", Code: Divergent}},
		"another level, and heard":    {with(unknown, heard), Result{Answer: Mismatched, Code: LevelChanged}, Plan{Status: "FAILED", Code: Divergent}},
		"not shown":                   {with(unknown, named), Result{Answer: Unclear, Code: Hidden}, Plan{Status: "UNKNOWN", Code: Hidden, Wait: 30 * time.Second}},
		"absent too early":            {with(unknown, func(s *Step) { s.Since = late - 1 }), Result{Answer: Absent}, Plan{Status: "UNKNOWN", Code: "UNCONFIRMED", Wait: 30 * time.Second}},
		"absent":                      {unknown, Result{Answer: Absent}, Plan{Status: "FAILED", Code: NotFound, Wait: time.Minute, Resend: true}},
		"absent for the last time":    {with(unknown, func(s *Step) { s.Tries = 5 }), Result{Answer: Absent}, Plan{Status: "FAILED", Code: NotFound}},
		"lost":                        {with(unknown, named), Result{Answer: Absent}, Plan{Status: "FAILED", Code: Lost}},
		"absent, and heard of":        {with(unknown, heard), Result{Answer: Absent}, Plan{Status: "UNKNOWN", Code: "UNCONFIRMED", Wait: soon}},
		"unfinished, and heard of":    {with(unknown, heard), Result{Answer: Unfinished, Reference: "V1"}, Plan{Status: "UNKNOWN", Code: "UNCONFIRMED", Wait: soon}},
		"unclear, and heard of":       {with(sending, heard), Result{Answer: Unclear, Code: "TIMEOUT"}, Plan{Status: "UNKNOWN", Code: "TIMEOUT", Wait: soon}},
		"unclear for long, and heard": {with(sending, func(s *Step) { s.Heard, s.Asked = true, time.Hour }), Result{Answer: Unclear, Code: "TIMEOUT"}, Plan{Status: "UNKNOWN", Code: "TIMEOUT", Wait: time.Microsecond}},
		"filed, and heard of":         {with(unknown, heard), Result{Answer: Filed, Reference: "V1"}, Plan{Status: "DONE", Wait: 30 * time.Second}},
		"refused, and heard of":       {with(sending, heard), Result{Answer: Refused, Code: "BAD"}, Plan{Status: "FAILED", Code: "BAD"}},
		"unfinished too early":        {with(unknown, func(s *Step) { s.Since = 0 }), Result{Answer: Unfinished, Reference: "V1"}, Plan{Status: "UNKNOWN", Code: "UNCONFIRMED", Wait: 30 * time.Second}},
		"unfinished":                  {unknown, Result{Answer: Unfinished, Reference: "V1"}, Plan{Status: "FAILED", Code: NotSubmitted, Wait: time.Minute, Resend: true}},
		"unfinished as known":         {with(unknown, named), Result{Answer: Unfinished}, Plan{Status: "FAILED", Code: NotSubmitted, Wait: time.Minute, Resend: true}},
	} {
		if got, err := c.in.Settle(c.at); err != nil || got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
	for name, c := range map[string]struct {
		at   Step
		in   Result
		want string
	}{
		"nothing":                     {sending, Result{}, Invalid},
		"filed without a number":      {sending, Result{Answer: Filed}, Invalid},
		"filed under a broken number": {sending, Result{Answer: Filed, Reference: "a b"}, Invalid},
		"filed with a reason":         {sending, Result{Answer: Filed, Reference: "V1", Code: "BAD"}, Invalid},
		"filed under another number":  {with(sending, named), Result{Answer: Filed, Reference: "V2"}, Conflict},
		"refused without a reason":    {sending, Result{Answer: Refused}, Invalid},
		"refused in its own words":    {sending, Result{Answer: Refused, Code: "no such person"}, Invalid},
		"refused by a search":         {unknown, Result{Answer: Refused, Code: "BAD"}, Invalid},
		"postponed by a search":       {unknown, Result{Answer: Postponed, Code: "BUSY"}, Invalid},
		"halted by a search":          {unknown, Result{Answer: Halted, Code: "BUSY"}, Invalid},
		"halted without a reason":     {sending, Result{Answer: Halted}, Invalid},
		"mismatched for no reason":    {unknown, Result{Answer: Mismatched}, Invalid},
		"refused as lost":             {sending, Result{Answer: Refused, Code: Lost}, Invalid},
		"refused as disputed":         {sending, Result{Answer: Refused, Code: Divergent}, Invalid},
		"postponed as missing":        {sending, Result{Answer: Postponed, Code: NotFound}, Invalid},
		"postponed as not handed in":  {sending, Result{Answer: Postponed, Code: NotSubmitted}, Invalid},
		"unclear without a reason":    {sending, Result{Answer: Unclear}, Invalid},
		"absent after sending":        {with(sending, func(s *Step) { s.Since = time.Hour }), Result{Answer: Absent}, Invalid},
		"absent under a number":       {unknown, Result{Answer: Absent, Reference: "V1"}, Invalid},
		"absent with a reason":        {unknown, Result{Answer: Absent, Code: "BAD"}, Invalid},
		"unfinished after sending":    {with(sending, named), Result{Answer: Unfinished}, Invalid},
		"unfinished without a number": {unknown, Result{Answer: Unfinished}, Invalid},
		"unfinished with a reason":    {with(unknown, named), Result{Answer: Unfinished, Code: "BAD"}, Invalid},
		"unfinished as somebody else": {with(unknown, named), Result{Answer: Unfinished, Reference: "V2"}, Conflict},
	} {
		if got, err := c.in.Settle(c.at); got != (Plan{}) || err == nil || err.(Refusal).Code != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}
