package decide

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExistingAnswerCheckpointKeepsItsEncoding(t *testing.T) {
	raw := []byte(`{"support":{"type":"noul","noul":0.92}}`)
	var answers map[string]Answer
	if !DecodeStrict(raw, &answers) || answers["support"].Type != Boolean || answers["support"].Probability == nil || *answers["support"].Probability != .92 {
		t.Fatal("existing boolean checkpoint was not restored", answers)
	}
	saved, err := json.Marshal(answers)
	if err != nil || string(saved) != string(raw) {
		t.Fatalf("existing checkpoint encoding changed: %s, %v", saved, err)
	}
}

// JSON null or a missing counter must never become a known zero-token bill.
func TestUsageRequiresBothCounters(t *testing.T) {
	for _, raw := range []string{`{}`, `null`, `{"input_tokens":null,"output_tokens":3}`, `{"input_tokens":3,"output_tokens":null}`, `{"input_tokens":3}`, `{"output_tokens":3}`, `{"input_tokens":-1,"output_tokens":3}`, `{"input_tokens":1000000001,"output_tokens":3}`, `{"INPUT_TOKENS":3,"output_tokens":3}`, `{"input_tokens":3,"output_tokens":3,"input_tokens":4}`} {
		var u Usage
		if err := u.UnmarshalJSON([]byte(raw)); err != ErrInvalid {
			t.Errorf("%s: %v", raw, err)
		}
	}
	var u Usage
	if err := u.UnmarshalJSON([]byte(`{"input_tokens":0,"output_tokens":7}`)); err != nil || u != (Usage{OutputTokens: 7}) {
		t.Fatalf("explicit counters refused: %+v %v", u, err)
	}
}

func TestDecodeStrictRefusesAmbiguousDocuments(t *testing.T) {
	type record struct {
		Name  string            `json:"name"`
		Items map[string]string `json:"items"`
	}
	for _, raw := range []string{`{"name":"a","name":"b"}`, `{"NAME":"a"}`, `{"name":"a","extra":1}`, `{"name":"a"} {}`, `{"items":{"k":"a","k":"b"}}`, strings.Repeat("[", 70) + strings.Repeat("]", 70)} {
		var r record
		if DecodeStrict([]byte(raw), &r) {
			t.Errorf("accepted %.40s", raw)
		}
	}
	var r record
	if !DecodeStrict([]byte(`{"name":"a","items":{"k":"x","K":"y"}}`), &r) || r.Items["K"] != "y" {
		t.Fatalf("user-defined keys lost their case: %+v", r)
	}
}

func TestValidID(t *testing.T) {
	for id, valid := range map[string]bool{"jev-1.13.0": true, "": false, " padded": false, "two words": false, "café": false, "tab\t": false, strings.Repeat("x", 129): false, strings.Repeat("x", 128): true} {
		if ValidID(id, 128) != valid {
			t.Errorf("%q: want %v", id, valid)
		}
	}
}
