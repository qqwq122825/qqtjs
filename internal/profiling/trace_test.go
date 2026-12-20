package profiling

import (
	"context"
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
