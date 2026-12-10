package llmwire

import (
	"encoding/json"
	"strings"
	"testing"
)

const strictNestedSchema = `{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":"integer","default":7},"nullable":{"type":["string","null"]},"options":{"$ref":"#/$defs/options"},"rows":{"type":"array","items":{"$ref":"#/$defs/options"}}},"required":["path","nullable"],"additionalProperties":false,"$defs":{"options":{"type":"object","properties":{"enabled":{"type":"boolean"},"label":{"type":"string","enum":["short","long"]},"child":{"$ref":"#/$defs/options"}},"required":["enabled"],"additionalProperties":false}}}`
const strictNestedArguments = `{"path":"note.md","limit":null,"nullable":null,"options":{"enabled":false,"label":null,"child":null},"rows":[{"enabled":true,"label":"short","child":{"enabled":false,"label":null,"child":null}}]}`

func TestStrictArgumentsRestoreOriginalSemantics(t *testing.T) {
	tests := []struct {
		name, schema, arguments, want string
		fail                          bool
	}{
		{"nested recursive references", strictNestedSchema, strictNestedArguments, `{"path":"note.md","nullable":null,"options":{"enabled":false},"rows":[{"enabled":true,"label":"short","child":{"enabled":false}}]}`, false},
		{"optional nullable preserved", `{"type":"object","properties":{"value":{"type":["string","null"]}},"additionalProperties":false}`, `{"value":null}`, `{"value":null}`, false},
		{"zeros and exact integers", `{"type":"object","properties":{"number":{"type":"integer"},"false":{"type":"boolean"},"empty":{"type":"string"},"rows":{"type":"array","items":{"type":"integer"}}},"additionalProperties":false}`, `{"number":9007199254740993,"false":false,"empty":"","rows":[]}`, `{"number":9007199254740993,"false":false,"empty":"","rows":[]}`, false},
		{"required null rejected", strictNestedSchema, `{"path":null,"nullable":null}`, "", true},
		{"missing required rejected", strictNestedSchema, `{"nullable":null}`, "", true},
		{"unknown null rejected", strictNestedSchema, `{"path":"note.md","nullable":null,"unknown":null}`, "", true},
		{"unknown nested null rejected", strictNestedSchema, `{"path":"note.md","nullable":null,"options":{"enabled":false,"unknown":null}}`, "", true},
		{"array null not omitted", strictNestedSchema, `{"path":"note.md","nullable":null,"rows":[null]}`, "", true},
		{"anyOf object", `{"type":"object","properties":{"value":{"anyOf":[{"type":"string"},{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":"integer"}},"required":["path"],"additionalProperties":false}]}},"required":["value"],"additionalProperties":false}`, `{"value":{"path":"note.md","limit":null}}`, `{"value":{"path":"note.md"}}`, false},
		{"root recursive reference", `{"type":"object","properties":{"name":{"type":"string"},"child":{"$ref":"#"}},"required":["name"],"additionalProperties":false}`, `{"name":"root","child":{"name":"child","child":null}}`, `{"name":"root","child":{"name":"child"}}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeStrictToolArguments(json.RawMessage(tt.schema), json.RawMessage(tt.arguments))
			if tt.fail {
				if err == nil {
					t.Fatalf("accepted invalid original arguments: %s", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want any
			decoder := json.NewDecoder(strings.NewReader(tt.want))
			decoder.UseNumber()
			decoder.Decode(&want)
			canonical, _ := json.Marshal(want)
			if string(got) != string(canonical) {
				t.Fatalf("got %s want %s", got, canonical)
			}
		})
	}
}

func TestStrictSchemasRejectUnrepresentableObjects(t *testing.T) {
	for _, additional := range []string{`true`, `{"type":"string"}`} {
		schema := json.RawMessage(`{"type":"object","properties":{"labels":{"type":"object","additionalProperties":` + additional + `}},"required":["labels"],"additionalProperties":false}`)
		_, err := StrictToolDefinitions([]Tool{{Name: "labels", Schema: schema}})
		if err == nil || !strings.Contains(err.Error(), "labels") || !strings.Contains(err.Error(), "unknown properties") {
			t.Fatalf("unrepresentable map silently changed: %v", err)
		}
	}
}
