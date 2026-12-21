package profiling

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestTraceNumericWhitelistAndContext(t *testing.T) {
	if Enabled(context.Background()) || !Enabled(WithTrace(context.Background())) {
		t.Fatal("context flag")
	}
	var nilTrace *Trace
	if nilTrace.Milliseconds() != nil || !nilTrace.Valid() {
		t.Fatal("nil trace")
	}
	tr := &Trace{}
	tr.NS[0] = 1000000
	if len(tr.Milliseconds()) != Count || tr.Milliseconds()["json_decode"] != 1 || !tr.Valid() {
		t.Fatal(tr)
	}
	tr.NS[0] = uint64(time.Hour) + 1
	if tr.Valid() {
		t.Fatal("unbounded duration")
	}
}

func TestAccountingModeEnum(t *testing.T) {
	tr := &Trace{Mode: 1}
	if tr.Accounting() != "query" || !tr.Valid() {
		t.Fatal(tr)
	}
	tr.Mode = 2
	if tr.Accounting() != "packed-v1" || !tr.Valid() {
		t.Fatal(tr)
	}
	tr.Mode = 3
	if tr.Valid() {
		t.Fatal("unknown mode accepted")
	}
}

func TestHostCPUWordsLegacyMaskAndNumericRoundTrip(t *testing.T) {
	old, err := DecodeWords(make([]uint64, Count+1))
	if err != nil || old.CPU != nil || old.CPUMilliseconds() != nil {
		t.Fatal("legacy changed", err)
	}
	oldJSON, _ := json.Marshal(old)
	if strings.Contains(string(oldJSON), "thread_cpu") {
		t.Fatal("legacy JSON changed")
	}
	words := make([]uint64, HostCPUWords)
	words[Count] = 2
	words[Count+1+6] = 123000
	words[Count*2+1] = 1 << 6
	tr, err := DecodeWords(words)
	if err != nil || tr.CPUMilliseconds()["header_routing"] != .123 || len(tr.CPUMilliseconds()) != 1 {
		t.Fatal(tr, err)
	}
	b, _ := json.Marshal(tr)
	var again Trace
	if json.Unmarshal(b, &again) != nil || !again.Valid() || again.CPUMilliseconds()["header_routing"] != .123 {
		t.Fatal("numeric roundtrip")
	}
	words[Count*2+1] = 0
	if _, err = DecodeWords(words); err == nil {
		t.Fatal("unmasked positive CPU accepted")
	}
	words[Count+1+6] = 0
	words[Count*2+1] = 1 << Count
	if _, err = DecodeWords(words); err == nil {
		t.Fatal("mask overflow")
	}
	if _, err = DecodeWords(make([]uint64, Count+2)); err == nil {
		t.Fatal("invalid length")
	}
	words[Count*2+1] = 1 << 6
	tr, err = DecodeWords(words)
	if err != nil || len(tr.CPUMilliseconds()) != 1 || tr.CPUMilliseconds()["header_routing"] != 0 {
		t.Fatal("valid zero lost")
	}
}
