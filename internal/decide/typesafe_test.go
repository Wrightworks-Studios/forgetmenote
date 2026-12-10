package decide

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var jev = TypeSafe{Model: "jev-1.13.0", RequestBytes: 65536, Questions: 32}

func claim() Request {
	return Request{State: "Synthetic claim and evidence", Questions: map[string]Question{"support": {Type: Boolean, Instructions: "Does evidence support the claim?"}}}
}

func answering(answer, usage string) []byte {
	return fmt.Appendf(nil, `{"model":"jev-1.13.0","answers":{"support":%s},"usage":%s}`, answer, usage)
}

// The request carries only model, state and questions, with Boolean as Noul,
// and the estimate adds question and typed-output allowances to its bytes.
func TestEncodeSendsTheNativeContract(t *testing.T) {
	body, estimate, err := jev.Encode(claim())
	want := `{"model":"jev-1.13.0","state":"Synthetic claim and evidence","questions":{"support":{"type":"noul","instructions":"Does evidence support the claim?"}}}`
	if err != nil || string(body) != want {
		t.Fatalf("request body: %s %v", body, err)
	}
	if estimate != int64(len(want))+512+512+64 {
		t.Fatalf("estimate %d", estimate)
	}
	r := claim()
	r.Questions["choice"] = Question{Type: Choice, Instructions: "Support?", Criteria: map[string]string{"support": "Source supports", "uncertain": "Unknown"}}
	r.Questions["score"] = Question{Type: Score, Instructions: "Relevance?", Criteria: []string{"unrelated", "related", "answers"}}
	body, estimate, err = jev.Encode(r)
	if err != nil || estimate != int64(len(body))+3*512+512+64+(64+128*2)+(64+128*3) {
		t.Fatalf("typed questions: %d %v", estimate, err)
	}
}

func TestEncodeAppliesBoundsBeforeSending(t *testing.T) {
	long := func(state, instructions int) Request {
		r := claim()
		r.State = strings.Repeat("x", state)
		r.Questions["support"] = Question{Type: Boolean, Instructions: strings.Repeat("q", instructions)}
		return r
	}
	cases := []struct {
		name  string
		codec TypeSafe
		r     Request
		want  error
	}{
		{"bytes", TypeSafe{Model: jev.Model, RequestBytes: 10, Questions: 32}, claim(), ErrLimit},
		{"context", jev, long(33000, 10), ErrLimit},
		{"question context", jev, long(16000, 17000), ErrLimit},
		{"questions", TypeSafe{Model: jev.Model, RequestBytes: 65536}, claim(), ErrInvalid},
		{"no state", jev, Request{Questions: claim().Questions}, ErrInvalid},
		{"unknown type", jev, Request{State: "s", Questions: map[string]Question{"q": {Type: "noul", Instructions: "native type"}}}, ErrInvalid},
		{"one choice", jev, Request{State: "s", Questions: map[string]Question{"q": {Type: Choice, Instructions: "i", Criteria: map[string]string{"only": "one"}}}}, ErrInvalid},
		{"one level", jev, Request{State: "s", Questions: map[string]Question{"q": {Type: Score, Instructions: "i", Criteria: []string{"one"}}}}, ErrInvalid},
		{"question ID", jev, Request{State: "s", Questions: map[string]Question{"two words": {Type: Boolean, Instructions: "i"}}}, ErrInvalid},
	}
	for _, tt := range cases {
		if _, _, err := tt.codec.Encode(tt.r); err != tt.want {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}

func TestDecodeRefusesInvalidAnswersAndKeepsUsage(t *testing.T) {
	tests := []struct {
		name, answer, usage string
		known               bool
	}{
		{"missing answer", `{}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"wrong type", `{"support":{"type":"choice","choice":"yes"}}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"non-native boolean", `{"support":{"type":"boolean","noul":0.8}}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"out of range", `{"support":{"type":"noul","noul":1.1}}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"missing probability", `{"support":{"type":"noul"}}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"missing usage", `{"support":{"type":"noul","noul":0.8}}`, `null`, false},
		{"partial usage", `{"support":{"type":"noul","noul":0.8}}`, `{"input_tokens":50}`, false},
		{"negative usage", `{"support":{"type":"noul","noul":0.8}}`, `{"input_tokens":-1,"output_tokens":8}`, false},
		{"extra answer", `{"support":{"type":"noul","noul":0.8},"invented":{"type":"noul","noul":0.8}}`, `{"input_tokens":50,"output_tokens":8}`, true},
		{"duplicate answer", `{"support":{"type":"noul","noul":0.8},"support":{"type":"noul","noul":0.2}}`, `{"input_tokens":50,"output_tokens":8}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := fmt.Appendf(nil, `{"model":"jev-1.13.0","answers":%s,"usage":%s}`, tt.answer, tt.usage)
			result, err := jev.Decode(body, claim())
			if !errors.Is(err, ErrInvalid) || (result.Usage != nil) != tt.known {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
}

func TestDecodeReturnsNativeBooleanAsProbability(t *testing.T) {
	result, err := jev.Decode(answering(`{"type":"noul","noul":0.92}`, `{"input_tokens":321,"output_tokens":17}`), claim())
	a := result.Answers["support"]
	if err != nil || result.Model != "jev-1.13.0" || a.Type != Boolean || a.Probability == nil || *a.Probability != .92 || *result.Usage != (Usage{321, 17}) {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestDecodeTypedChoiceAndScore(t *testing.T) {
	for _, mutate := range []string{"valid", "wrong choice", "missing level", "wrong legend", "wrong model", "score range", "invalid sum"} {
		t.Run(mutate, func(t *testing.T) {
			body := `{"model":"jev-1.13.0","answers":{"choice":{"type":"choice","choice":"support","probabilities":{"support":0.95,"uncertain":0.05},"confidence":0.9},"score":{"type":"score","score":1.94,"probabilities":{"0":0.02,"1":0.03,"2":0.95},"confidence":0.91,"legend":{"0":"unrelated","1":"related","2":"answers"}}},"usage":{"input_tokens":100,"output_tokens":60}}`
			switch mutate {
			case "wrong choice":
				body = strings.Replace(body, `"choice":"support"`, `"choice":"uncertain"`, 1)
			case "missing level":
				body = strings.Replace(body, `"0":0.02,`, "", 1)
			case "wrong legend":
				body = strings.Replace(body, `"0":"unrelated"`, `"0":"injected"`, 1)
			case "wrong model":
				body = strings.Replace(body, "jev-1.13.0", "other-model", 1)
			case "score range":
				body = strings.Replace(body, `"score":1.94`, `"score":2.1`, 1)
			case "invalid sum":
				body = strings.Replace(body, `"2":0.95`, `"2":0.15`, 1)
			}
			r := Request{State: "s", Questions: map[string]Question{"choice": {Type: "choice", Instructions: "Support?", Criteria: map[string]string{"support": "Source supports", "uncertain": "Unknown"}}, "score": {Type: "score", Instructions: "Relevance?", Criteria: []string{"unrelated", "related", "answers"}}}}
			_, err := jev.Decode([]byte(body), r)
			if (err == nil) != (mutate == "valid") {
				t.Fatalf("%s: %v", mutate, err)
			}
		})
	}
}

func TestDecodeRefusesMalformedAnswersButKeepsTheirUsage(t *testing.T) {
	for _, answer := range []string{`{"type":"noul","noul":"bad"}`, `{"type":"noul","noul":0.9,"unexpected":"bad"}`, `{"type":"choice","TYPE":"noul","noul":0.9}`, `{"type":"noul","noul":null,"NOUL":0.9}`} {
		result, err := jev.Decode(answering(answer, `{"input_tokens":876,"output_tokens":54}`), claim())
		if !errors.Is(err, ErrInvalid) || len(result.Answers) > 0 || result.Usage == nil || *result.Usage != (Usage{876, 54}) || result.Model != "jev-1.13.0" {
			t.Errorf("%s: %+v %v", answer, result, err)
		}
	}
}

func TestDecodeRefusesNullProbabilities(t *testing.T) {
	for _, kind := range []string{"choice", "score"} {
		answer := `{"type":"choice","choice":"yes","confidence":1,"probabilities":{"yes":1,"no":null}}`
		q := Question{Type: "choice", Instructions: "Supported?", Criteria: map[string]string{"yes": "Supported", "no": "Unsupported"}}
		if kind == "score" {
			answer = `{"type":"score","score":0,"confidence":1,"probabilities":{"0":1,"1":null},"legend":{"0":"unsupported","1":"supported"}}`
			q = Question{Type: "score", Instructions: "Supported?", Criteria: []string{"unsupported", "supported"}}
		}
		r := claim()
		r.Questions["support"] = q
		result, err := jev.Decode(answering(answer, `{"input_tokens":777,"output_tokens":33}`), r)
		if !errors.Is(err, ErrInvalid) || len(result.Answers) > 0 || result.Usage == nil || *result.Usage != (Usage{777, 33}) {
			t.Errorf("%s: null accepted as a probability: %+v %v", kind, result, err)
		}
	}
}

func TestDecodeAcceptsRoundedDistributionsOfEveryChoiceSize(t *testing.T) {
	for _, probability := range []float64{.06, .09} {
		criteria := map[string]string{}
		probabilities := map[string]float64{}
		for i := 0; i < 18; i++ {
			key := fmt.Sprintf("option-%d", i)
			criteria[key] = key
			probabilities[key] = probability
		}
		body, _ := json.Marshal(map[string]any{"model": "jev-1.13.0", "answers": map[string]any{"support": map[string]any{"type": "choice", "choice": "option-0", "confidence": 0, "probabilities": probabilities}}, "usage": map[string]int{"input_tokens": 876, "output_tokens": 54}})
		r := claim()
		r.Questions["support"] = Question{Type: "choice", Instructions: "Which option?", Criteria: criteria}
		if _, err := jev.Decode(body, r); (err == nil) != (probability == .06) {
			t.Errorf("rounded distribution %v: %v", probability, err)
		}
	}
}

func TestDecodeKeepsUserDefinedKeysCaseSensitive(t *testing.T) {
	r := claim()
	r.Questions["SUPPORT"] = Question{Type: "choice", Instructions: "Which?", Criteria: map[string]string{"yes": "first", "YES": "second"}}
	body := `{"model":"jev-1.13.0","answers":{"support":{"type":"noul","noul":0.9},"SUPPORT":{"type":"choice","choice":"yes","confidence":0.8,"probabilities":{"yes":0.9,"YES":0.1}}},"usage":{"input_tokens":60,"output_tokens":20}}`
	result, err := jev.Decode([]byte(body), r)
	if err != nil || len(result.Answers) != 2 || result.Answers["SUPPORT"].Probabilities["YES"] != .1 {
		t.Fatalf("case-sensitive user keys collapsed: %+v %v", result, err)
	}
}

func TestDecodeAcceptsAVersionedModelForAnAlias(t *testing.T) {
	for model, valid := range map[string]bool{"jev-1.13.0": true, "jev-2.0.1": true, "jev-latest": false, "other-model": false} {
		body := strings.Replace(string(answering(`{"type":"noul","noul":0.92}`, `{"input_tokens":1,"output_tokens":1}`)), "jev-1.13.0", model, 1)
		result, err := TypeSafe{Model: "jev-latest", RequestBytes: 65536, Questions: 32}.Decode([]byte(body), claim())
		if (err == nil) != valid || result.Model != model {
			t.Errorf("%s: %+v %v", model, result, err)
		}
	}
}

// Usage is read from any response, whatever its status or answers, unless a
// duplicate, alias or damaged body makes it ambiguous.
func TestAccountingIsIndependentOfAnswersAndAmbiguityStaysUnknown(t *testing.T) {
	known := []string{
		`{"model":"jev-1.13.0","error":"private-marker","usage":{"input_tokens":876,"output_tokens":54}}`,
		`{"model":"jev-1.13.0","answers":{"support":{"type":"noul","noul":0.9},"support":{"type":"noul","noul":0.1}},"usage":{"input_tokens":876,"output_tokens":54}}`,
	}
	for _, body := range known {
		if got := TypeSafeAccounting([]byte(body)); got.Model != "jev-1.13.0" || got.Usage == nil || *got.Usage != (Usage{876, 54}) {
			t.Errorf("lost usage: %+v from %s", got, body)
		}
	}
	unknown := []string{
		`{"model":"jev-1.13.0","usage":{"input_tokens":876,"output_tokens":54},"usage":{"input_tokens":1,"output_tokens":2}}`,
		`{"model":"jev-1.13.0","usage":{"INPUT_TOKENS":876,"output_tokens":54}}`,
		`{"model":"jev-1.13.0","USAGE":{"input_tokens":876,"output_tokens":54}}`,
		`{"model":"jev-1.13.0","usage":{"input_tokens":876,"output_tokens":54}`,
		`{"model":"jev-1.13.0","usage":{"input_tokens":1,"input_tokens":999,"output_tokens":3}}`,
		`{"model":"jev-1.13.0","usage":{"input_tokens":"bad","output_tokens":3}}`,
		`private provider body`,
	}
	for _, body := range unknown {
		if got := TypeSafeAccounting([]byte(body)); got.Usage != nil {
			t.Errorf("ambiguous usage became known: %+v from %s", got, body)
		}
	}
	if got := TypeSafeAccounting([]byte(`{"model":"two words"}`)); got.Model != "" {
		t.Errorf("invalid model kept: %q", got.Model)
	}
}
