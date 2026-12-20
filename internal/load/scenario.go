package load

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
)

// A scenario is data. The scheduler, transport and assertions know no business fields.
type round struct {
	Send   json.RawMessage `json:"send"`
	Expect map[string]any  `json:"expect"`
}

func (r round) matches(b []byte) bool {
	var got map[string]any
	if json.Unmarshal(b, &got) != nil || len(got) != len(r.Expect) {
		return false
	}
	for k, want := range r.Expect {
		v, ok := got[k]
		if !ok || !reflect.DeepEqual(v, want) {
			return false
		}
	}
	return true
}
func scenario(file, mode, level string, delay int) ([]round, error) {
	if file != "" {
		f, err := os.Open(file)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 65537))
		var steps []round
		if err != nil || len(data) > 65536 || json.Unmarshal(data, &steps) != nil || len(steps) < 1 || len(steps) > 16 || mode == "post" && len(steps) != 1 {
			return nil, errors.New("invalid scenario")
		}
		for _, s := range steps {
			if (mode == "post" && len(s.Send) == 0) || len(s.Send) > 65536 || len(s.Expect) == 0 {
				return nil, errors.New("invalid send or expect")
			}
		}
		return steps, nil
	}
	if delay < 0 || delay > 3000 {
		return nil, errors.New("invalid delay")
	}
	vectors := map[string][2]float64{"small": {941747143, 796707873}, "medium": {992668523, 234068833}, "large": {477683653, 58563849}}
	v, ok := vectors[level]
	if !ok {
		return nil, fmt.Errorf("unknown workload %q", level)
	}
	payload := func(m map[string]any) json.RawMessage {
		if level != "small" {
			m["workload"] = level
		}
		if delay > 0 {
			m["delay_ms"] = delay
		}
		b, _ := json.Marshal(m)
		return b
	}
	const a, b, c = "demo-07", "sample-data", "finish"
	out := map[string]any{"X-Field-A": a, "X-Field-B": b, "result": v[0]}
	if mode == "post" {
		return []round{{payload(map[string]any{"id": a, "blob": b}), out}}, nil
	}
	out["step"] = "S2"
	return []round{
		{nil, map[string]any{"step": "S1", "X-Field-A": a}},
		{payload(map[string]any{"step": "F1", "X-Field-B": b}), out},
		{payload(map[string]any{"step": "F2", "X-Field-C": c}), map[string]any{"step": "S3", "X-Field-A": a, "X-Field-B": b, "X-Field-C": c, "result": v[1]}},
	}, nil
}
