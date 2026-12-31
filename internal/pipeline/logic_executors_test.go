package pipeline

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

func nodeWith(t model.PipelineNodeType, data string) model.PipelineNode {
	n := model.PipelineNode{ID: "n", Type: t}
	if data != "" {
		n.Data = json.RawMessage(data)
	}
	return n
}

func TestCompareExecutor(t *testing.T) {
	e := NewCompareExecutor()
	cases := []struct {
		data   string
		inputs map[string]interface{}
		want   bool
	}{
		{`{"op":"gt","threshold":0.5}`, map[string]interface{}{"value": 0.7}, true},
		{`{"op":"gt","threshold":0.5}`, map[string]interface{}{"value": 0.5}, false},
		{`{"op":"gte","threshold":0.5}`, map[string]interface{}{"value": 0.5}, true},
		{`{"op":"lt","threshold":0.5}`, map[string]interface{}{"value": 0.2}, true},
		{`{"op":"eq","threshold":1}`, map[string]interface{}{"value": 1.0}, true},
		{`{"op":"ne","threshold":1}`, map[string]interface{}{"value": 1.0}, false},
		// A connected threshold port wins over the configured one.
		{`{"op":"gt","threshold":0.9}`, map[string]interface{}{"value": 0.7, "threshold": 0.5}, true},
		// Default op is gt.
		{``, map[string]interface{}{"value": 1.0}, true},
	}
	for _, c := range cases {
		res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, c.data), c.inputs, ExecutionContext{})
		if err != nil {
			t.Fatalf("%s %v: %v", c.data, c.inputs, err)
		}
		if res.OutputValues["result"] != c.want {
			t.Errorf("%s %v: expected %v, got %v", c.data, c.inputs, c.want, res.OutputValues["result"])
		}
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, ""), map[string]interface{}{}, ExecutionContext{}); err == nil {
		t.Error("missing value must fail")
	}
	textCases := []struct {
		data string
		text string
		want bool
	}{
		{`{"op":"eq","expected":"hors_sujet"}`, "hors_sujet", true},
		{`{"op":"eq","expected":"hors_sujet"}`, " Hors_Sujet ", true},
		{`{"op":"eq","expected":"hors_sujet"}`, "support", false},
		{`{"op":"ne","expected":"hors_sujet"}`, "support", true},
		// An absent op reads as eq.
		{`{"expected":"support"}`, "support", true},
	}
	for _, c := range textCases {
		res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, c.data), map[string]interface{}{"text": c.text}, ExecutionContext{})
		if err != nil {
			t.Fatalf("%s %q: %v", c.data, c.text, err)
		}
		if res.OutputValues["result"] != c.want {
			t.Errorf("%s %q: expected %v, got %v", c.data, c.text, c.want, res.OutputValues["result"])
		}
	}
	for _, data := range []string{`{"op":"lt","expected":"x"}`, `{"op":"gt","expected":"x"}`} {
		if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, data), map[string]interface{}{"text": "x"}, ExecutionContext{}); err == nil {
			t.Errorf("%s: an ordering op on text must fail", data)
		}
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, `{"op":"eq"}`), map[string]interface{}{"text": "x"}, ExecutionContext{}); err == nil {
		t.Error("an empty expected string must fail rather than yield a constant")
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, `{"op":"eq","expected":"x"}`), map[string]interface{}{"text": "x", "value": 1.0}, ExecutionContext{}); err == nil {
		t.Error("value and text both connected must fail rather than silently prefer text")
	}
	// The wiring decides the mode: a text port fed by a number is reported as
	// such, and never falls back to the numeric comparison.
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, `{"op":"eq","expected":"x"}`), map[string]interface{}{"text": 0.7, "value": 1.0}, ExecutionContext{}); err == nil || !strings.Contains(err.Error(), "both connected") {
		t.Errorf("both ports wired with a numeric text must still fail on the wiring, got %v", err)
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, `{"op":"eq","expected":"x"}`), map[string]interface{}{"text": 0.7}, ExecutionContext{}); err == nil || !strings.Contains(err.Error(), "text port received") {
		t.Errorf("a numeric text must name the text port, got %v", err)
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeCompare, `{"op":"between"}`), map[string]interface{}{"value": 1.0}, ExecutionContext{}); err == nil {
		t.Error("unknown op must fail")
	}
}

func TestSelectExecutor(t *testing.T) {
	e := NewSelectExecutor()
	in := map[string]interface{}{"condition": true, "when_true": "org/big", "when_false": "org/small"}
	res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeSelect, ""), in, ExecutionContext{})
	if err != nil || res.OutputValues["value"] != "org/big" {
		t.Fatalf("true branch: %v %v", res, err)
	}
	in["condition"] = false
	res, _ = e.Forward(context.Background(), nodeWith(model.NodeTypeSelect, ""), in, ExecutionContext{})
	if res.OutputValues["value"] != "org/small" {
		t.Errorf("false branch: %v", res.OutputValues)
	}
	delete(in, "when_false")
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeSelect, ""), in, ExecutionContext{}); err == nil {
		t.Error("missing branch must fail")
	}
}

func TestMathExecutor(t *testing.T) {
	e := NewMathExecutor()
	in := map[string]interface{}{"a": 1.0, "b": 2.0, "d": 6.0}
	cases := map[string]float64{
		`{"op":"sum"}`:                          9,
		`{"op":"avg"}`:                          3,
		`{"op":"min"}`:                          1,
		`{"op":"max"}`:                          6,
		`{"op":"product"}`:                      12,
		`{"op":"weighted","weights":[1,1,1,0]}`: 1.5, // (1+2+0*6)/(1+1+0)
		``:                                      9,
	}
	for data, want := range cases {
		res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeMath, data), in, ExecutionContext{})
		if err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		if res.OutputValues["result"] != want {
			t.Errorf("%s: expected %v, got %v", data, want, res.OutputValues["result"])
		}
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeMath, ""), map[string]interface{}{}, ExecutionContext{}); err == nil {
		t.Error("no input must fail")
	}
}

func TestSampleExecutor_StablePerUser(t *testing.T) {
	e := NewSampleExecutor()
	node := nodeWith(model.NodeTypeSample, `{"percent":50,"key":"user","salt":"x"}`)
	first, _ := e.Forward(context.Background(), node, nil, ExecutionContext{UserID: "alice"})
	second, _ := e.Forward(context.Background(), node, nil, ExecutionContext{UserID: "alice"})
	if first.OutputValues["bucket"] != second.OutputValues["bucket"] {
		t.Error("the same user must land in the same bucket")
	}
	b := first.OutputValues["bucket"].(float64)
	if b < 0 || b >= 100 {
		t.Errorf("bucket out of range: %v", b)
	}
	if first.OutputValues["selected"] != (b < 50) {
		t.Errorf("selected must follow the bucket: %v", first.OutputValues)
	}

	// Over many users roughly the configured share is selected.
	selected := 0
	for i := 0; i < 2000; i++ {
		res, _ := e.Forward(context.Background(), node, nil, ExecutionContext{UserID: "user-" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+(i/676)%26))})
		if res.OutputValues["selected"] == true {
			selected++
		}
	}
	if selected < 800 || selected > 1200 {
		t.Errorf("expected about 50%% selected, got %d/2000", selected)
	}
}

func TestSampleExecutor_ZeroAndFull(t *testing.T) {
	e := NewSampleExecutor()
	none, _ := e.Forward(context.Background(), nodeWith(model.NodeTypeSample, `{"percent":0,"key":"random"}`), nil, ExecutionContext{})
	all, _ := e.Forward(context.Background(), nodeWith(model.NodeTypeSample, `{"percent":100,"key":"token"}`), nil, ExecutionContext{TokenID: "t"})
	if none.OutputValues["selected"] != false || all.OutputValues["selected"] != true {
		t.Errorf("0%% selects nothing and 100%% everything: %v %v", none.OutputValues, all.OutputValues)
	}
}

func TestContextExecutor(t *testing.T) {
	e := NewContextExecutor()
	e.now = func() time.Time { return time.Date(2026, 9, 5, 22, 30, 0, 0, time.UTC) } // a Saturday, 22:30 UTC
	ec := ExecutionContext{UserID: "u", OrgID: "o", TokenID: "t", DisplayName: "Ada", TargetModelName: "org/x"}

	res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeContext, `{"timezone":"Europe/Paris"}`), nil, ec)
	if err != nil {
		t.Fatal(err)
	}
	out := res.OutputValues
	if out["user_id"] != "u" || out["org_id"] != "o" || out["token_id"] != "t" || out["display_name"] != "Ada" || out["requested_model"] != "org/x" {
		t.Errorf("identity outputs: %v", out)
	}
	if out["hour"] != 0.5 || out["weekday"] != "sunday" || out["is_weekend"] != true {
		t.Errorf("expected Sunday 00:30 in Paris, got %v", out)
	}
	if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeContext, `{"timezone":"Mars/Olympus"}`), nil, ec); err == nil {
		t.Error("unknown timezone must fail")
	}
}

func TestDateRangeExecutor(t *testing.T) {
	e := NewDateRangeExecutor()
	e.now = func() time.Time { return time.Date(2027, 1, 31, 23, 30, 0, 0, time.UTC) } // already February in Paris
	const january = `"ranges":[{"start":"2027-01-01","end":"2027-01-31"}]`
	for data, want := range map[string]bool{
		"{" + january + "}":                               true,
		`{"timezone":"Europe/Paris",` + january + "}":     false,
		`{"timezone":"America/New_York",` + january + "}": true,
	} {
		res, err := e.Forward(context.Background(), nodeWith(model.NodeTypeDateRange, data), nil, ExecutionContext{})
		if err != nil {
			t.Fatal(err)
		}
		if res.OutputValues["active"] != want {
			t.Errorf("%s: got %v, want %v", data, res.OutputValues["active"], want)
		}
	}
	for _, data := range []string{"", `{"ranges":[{}]}`, `{"timezone":"Mars/Olympus",` + january + "}", `{"ranges":[{"start":"demain"}]}`} {
		if _, err := e.Forward(context.Background(), nodeWith(model.NodeTypeDateRange, data), nil, ExecutionContext{}); err == nil {
			t.Errorf("%q must fail", data)
		}
	}
}

func TestNoteExecutor(t *testing.T) {
	res, err := NewNoteExecutor().Forward(context.Background(), nodeWith(model.NodeTypeNote, `{"text":"hello"}`), nil, ExecutionContext{})
	if err != nil || len(res.OutputValues) != 0 {
		t.Errorf("note must be inert: %v %v", res, err)
	}
}

type recordingEmitter struct{ events []model.Event }

func (r *recordingEmitter) Emit(_ context.Context, e model.Event) { r.events = append(r.events, e) }

func TestTraceExecutor(t *testing.T) {
	em := &recordingEmitter{}
	e := NewTraceExecutor(em)
	in := map[string]interface{}{"s1": "code", "n1": 0.75, "b1": true}
	_, err := e.Forward(context.Background(), model.PipelineNode{ID: "tr", Type: model.NodeTypeTrace, Data: json.RawMessage(`{"label":"after scoring","severity":"warning"}`)}, in, ExecutionContext{OrgID: "o", UserID: "u"})
	if err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 {
		t.Fatalf("expected one event, got %d", len(em.events))
	}
	ev := em.events[0]
	if ev.Type() != "pipeline.trace" || ev.Severity() != model.SeverityWarning || ev.Message() != "after scoring" {
		t.Errorf("unexpected event: type=%s sev=%s msg=%s", ev.Type(), ev.Severity(), ev.Message())
	}
	attrs := ev.Attributes()
	if attrs["port.s1"] != "code" || attrs["port.n1"] != "0.75" || attrs["port.b1"] != "true" || attrs["node_id"] != "tr" {
		t.Errorf("unexpected attributes: %v", attrs)
	}

	// Without an emitter the node still runs.
	if _, err := NewTraceExecutor(nil).Forward(context.Background(), nodeWith(model.NodeTypeTrace, ""), in, ExecutionContext{}); err != nil {
		t.Error(err)
	}
}

// TestTraceExecutor_Condition checks that the condition port decides whether
// the event is recorded, and that it is never recorded as an attribute.
func TestTraceExecutor_Condition(t *testing.T) {
	cases := []struct {
		name      string
		condition any
		connected bool
		want      bool
	}{
		{"not connected", nil, false, true},
		{"true", true, true, true},
		{"false", false, true, false},
		{"non-zero number", 0.9, true, true},
		{"zero", 0.0, true, false},
		{"neither boolean nor number", "oui", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			em := &recordingEmitter{}
			in := map[string]interface{}{"budget_pressure": 0.93}
			if tc.connected {
				in[model.TraceConditionPort] = tc.condition
			}
			res, err := NewTraceExecutor(em).Forward(context.Background(),
				model.PipelineNode{ID: "tr", Type: model.NodeTypeTrace, Data: json.RawMessage(`{"label":"fin-de-budget","severity":"warning"}`)},
				in, ExecutionContext{OrgID: "o", UserID: "u"})
			if err != nil {
				t.Fatal(err)
			}
			if len(res.OutputValues) != 0 {
				t.Errorf("a trace has no output: %v", res.OutputValues)
			}
			if got := len(em.events) == 1; got != tc.want {
				t.Fatalf("recorded = %v (%d event(s)), want %v", got, len(em.events), tc.want)
			}
			if !tc.want {
				return
			}
			attrs := em.events[0].Attributes()
			if _, ok := attrs["port."+model.TraceConditionPort]; ok {
				t.Errorf("the condition is recorded as an attribute: %v", attrs)
			}
			if attrs["port.budget_pressure"] != "0.93" {
				t.Errorf("attributes = %v", attrs)
			}
		})
	}
}

// TestTraceExecutor_DeclaredConditionPort checks that a trace saved before the
// condition port existed, declaring a port of that name, keeps recording it
// as a value instead of falling silent on a false.
func TestTraceExecutor_DeclaredConditionPort(t *testing.T) {
	em := &recordingEmitter{}
	node := model.PipelineNode{ID: "tr", Type: model.NodeTypeTrace,
		Data: json.RawMessage(`{"label":"ancien","inputs":[{"name":"condition","portType":"boolean"}]}`)}
	if _, err := NewTraceExecutor(em).Forward(context.Background(), node,
		map[string]interface{}{model.TraceConditionPort: false}, ExecutionContext{OrgID: "o", UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if len(em.events) != 1 {
		t.Fatalf("recorded %d event(s), want 1", len(em.events))
	}
	if got := em.events[0].Attributes()["port."+model.TraceConditionPort]; got != "false" {
		t.Errorf("port.condition = %q, want the declared value false", got)
	}
}
