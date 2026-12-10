package decide

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

// TypeSafe encodes requests for TypeSafe's Jev decision API and checks its
// answers. Boolean questions travel as Jev's Noul questions; answers come back
// as Boolean probabilities. The host sends the request and reads the response.
type TypeSafe struct {
	// Model is the requested model. The jev-latest and jev-preview aliases
	// accept an answer from any versioned Jev model.
	Model string
	// RequestBytes bounds the encoded request and Questions its question count.
	RequestBytes int
	Questions    int
}

func jsonValue(v any, nullable bool) bool {
	if v == nil {
		return nullable
	}
	switch x := v.(type) {
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return false
}

// Encode returns the request body and a conservative token estimate to
// reserve before sending it. A request over a bound fails with ErrLimit and a
// malformed one with ErrInvalid, before anything is sent.
func (t TypeSafe) Encode(r Request) ([]byte, int64, error) {
	questions := make(map[string]Question, len(r.Questions))
	for id, question := range r.Questions {
		switch question.Type {
		case Boolean:
			question.Type = "noul"
		case Choice, Score:
		default:
			return nil, 0, ErrInvalid
		}
		questions[id] = question
	}
	raw, err := json.Marshal(struct {
		Model     string              `json:"model"`
		State     any                 `json:"state"`
		Questions map[string]Question `json:"questions"`
	}{t.Model, r.State, questions})
	if err != nil {
		return nil, 0, ErrInvalid
	}
	if len(raw) > t.RequestBytes {
		return nil, 0, ErrLimit
	}
	var normalized struct {
		State     any                 `json:"state"`
		Questions map[string]Question `json:"questions"`
	}
	if json.Unmarshal(raw, &normalized) != nil || !jsonValue(normalized.State, false) || len(normalized.Questions) == 0 || len(normalized.Questions) > t.Questions {
		return nil, 0, ErrInvalid
	}
	state, _ := json.Marshal(normalized.State)
	output := int64(512)
	for id, q := range normalized.Questions {
		// Jev has separate combined-request and state-plus-one-question context
		// limits. Byte bounds are conservative; they are not token accounting.
		question, _ := json.Marshal(q)
		if len(state)+len(question) > 32768 {
			return nil, 0, ErrLimit
		}
		if !ValidID(id, 80) || !jsonValue(q.Instructions, false) {
			return nil, 0, ErrInvalid
		}
		switch q.Type {
		case "noul":
			if q.Criteria != nil {
				m, ok := q.Criteria.(map[string]any)
				if !ok || len(m) == 0 || len(m) > 2 {
					return nil, 0, ErrInvalid
				}
				for k, v := range m {
					if (k != "true" && k != "false") || !jsonValue(v, false) {
						return nil, 0, ErrInvalid
					}
				}
			}
			output += 64
		case "choice":
			m, ok := q.Criteria.(map[string]any)
			if !ok || len(m) < 2 || len(m) > 255 {
				return nil, 0, ErrInvalid
			}
			for k, v := range m {
				if !ValidID(k, 80) || !jsonValue(v, true) {
					return nil, 0, ErrInvalid
				}
			}
			output += int64(64 + 128*len(m))
		case "score":
			a, ok := q.Criteria.([]any)
			if !ok || len(a) < 2 || len(a) > 10 {
				return nil, 0, ErrInvalid
			}
			for _, v := range a {
				if !jsonValue(v, false) {
					return nil, 0, ErrInvalid
				}
			}
			output += int64(64 + 128*len(a))
		default:
			return nil, 0, ErrInvalid
		}
	}
	// The API has no max_tokens parameter. Byte-based input plus question overhead
	// and bounded typed output is a deliberately conservative estimate, not a bill.
	return raw, int64(len(raw)) + int64(len(r.Questions))*512 + output, nil
}

// Decode reads the body of a successful response to the request r. Every
// answer must be present, of its question's type and valid, the model must be
// the requested one and usage must be reported, or Decode fails with
// ErrInvalid. Even then the Result carries the model and usage that can be
// accounted for, so the host can settle what it paid.
func (t TypeSafe) Decode(body []byte, r Request) (Result, error) {
	accounted := TypeSafeAccounting(body)
	var wire struct {
		Model   string                  `json:"model"`
		Answers map[string]answerRecord `json:"answers"`
		Usage   *Usage                  `json:"usage"`
	}
	if !DecodeStrict(body, &wire) {
		return accounted, ErrInvalid
	}
	result := Result{Model: wire.Model, Answers: make(map[string]Answer, len(wire.Answers)), Usage: accounted.Usage}
	for id, answer := range wire.Answers {
		if answer.Type != "noul" && answer.Type != Choice && answer.Type != Score {
			return accounted, ErrInvalid
		}
		result.Answers[id] = answer.normalized()
	}

	if result.Usage == nil || !matchesModel(t.Model, result.Model) || validateAnswers(r, result.Answers) != nil {
		return result, ErrInvalid
	}
	return result, nil
}
func probability(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1 }
func validateAnswers(r Request, answers map[string]Answer) error {
	if len(r.Questions) != len(answers) {
		return ErrInvalid
	}
	// Normalize JSON-shaped criteria for callers using []string or typed maps.
	raw, _ := json.Marshal(r)
	var normalized Request
	if json.Unmarshal(raw, &normalized) != nil {
		return ErrInvalid
	}
	for id, q := range normalized.Questions {
		a, ok := answers[id]
		if !ok || a.Type != q.Type {
			return ErrInvalid
		}
		if q.Type == Boolean {
			if a.Probability == nil || !probability(*a.Probability) || a.Score != nil || a.Choice != "" || a.Confidence != nil || len(a.Probabilities) > 0 || len(a.Legend) > 0 {
				return ErrInvalid
			}
			continue
		}
		if a.Probability != nil || a.Confidence == nil || !probability(*a.Confidence) {
			return ErrInvalid
		}
		expected := map[string]bool{}
		if q.Type == "choice" {
			for k := range q.Criteria.(map[string]any) {
				expected[k] = true
			}
			if !expected[a.Choice] || a.Score != nil || len(a.Legend) > 0 {
				return ErrInvalid
			}
		} else {
			levels := q.Criteria.([]any)
			for i := range levels {
				expected[strconv.Itoa(i)] = true
			}
			if a.Choice != "" || a.Score == nil || math.IsNaN(*a.Score) || *a.Score < 0 || *a.Score > float64(len(levels)-1) || len(a.Legend) != len(expected) {
				return ErrInvalid
			}
			for k, v := range a.Legend {
				var description any
				index, err := strconv.Atoi(k)
				if !expected[k] || err != nil || json.Unmarshal(v, &description) != nil || !reflect.DeepEqual(description, levels[index]) {
					return ErrInvalid
				}
			}
		}
		if len(a.Probabilities) != len(expected) {
			return ErrInvalid
		}
		lower, upper := 0.0, 0.0
		for k, p := range a.Probabilities {
			if !expected[k] || !probability(p) {
				return ErrInvalid
			}
			lower += math.Max(0, p-0.005)
			upper += math.Min(1, p+0.005)
			if q.Type == "choice" && p > a.Probabilities[a.Choice]+0.011 {
				return ErrInvalid
			}
		}
		// Provider distributions are rounded to two decimal places on the wire.
		if lower > 1.00001 || upper < 0.99999 {
			return ErrInvalid
		}
	}
	return nil
}

var versionedModel = regexp.MustCompile(`^jev-[0-9]+\.[0-9]+\.[0-9]+$`)

func matchesModel(requested, returned string) bool {
	if requested == "jev-latest" || requested == "jev-preview" {
		return versionedModel.MatchString(returned)
	}
	return requested == returned
}

// TypeSafeAccounting reads the model and usage from any TypeSafe response
// body, whatever its HTTP status and however malformed its answers. A field
// it cannot read unambiguously stays unknown: an empty model, nil usage.
//
// Accounting is independent of HTTP status and malformed judgments. Decode the
// top-level object without resolving duplicates inside unrelated answer data.
func TypeSafeAccounting(raw []byte) Result {
	if !json.Valid(raw) {
		return Result{}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return Result{}
	}
	values := map[string]json.RawMessage{}
	ambiguous := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		if err != nil {
			return Result{}
		}
		key := token.(string)
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return Result{}
		}
		canonical := strings.ToLower(key)
		if canonical != "model" && canonical != "usage" {
			continue
		}
		if _, exists := values[canonical]; exists || key != canonical {
			ambiguous[canonical] = true
		}
		values[canonical] = value
	}
	result := Result{}
	if !ambiguous["model"] && json.Unmarshal(values["model"], &result.Model) == nil && !ValidID(result.Model, 128) {
		result.Model = ""
	}
	var usage Usage
	if !ambiguous["usage"] && json.Unmarshal(values["usage"], &usage) == nil {
		result.Usage = &usage
	}
	return result
}
