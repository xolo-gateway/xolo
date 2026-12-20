package org

import (
	"bytes"
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
)

// resetInInput finds the countdown input of the first constraint the plan
// editor renders.
var resetInInput = regexp.MustCompile(`<input[^>]*name="plan_c[^"]*_reset_in"[^>]*>`)
var inputValue = regexp.MustCompile(`value="([^"]*)"`)

// The countdown the plan editor fills in must be one the form reads back: a
// provider saved as rendered keeps its fixed window, whatever is left of it,
// even in its last minute or for a window shorter than a minute.
func TestSubscriptionPlanEditor_ResetInReadsBack(t *testing.T) {
	for _, tc := range []struct {
		name      string
		duration  time.Duration
		remaining time.Duration
	}{
		{"hours left", 5 * time.Hour, 4*time.Hour + 29*time.Minute + 30*time.Second},
		{"last minute", 5 * time.Hour, 30 * time.Second},
		{"last second", 5 * time.Hour, 400 * time.Millisecond},
		{"window under a minute", 45 * time.Second, 20 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			anchor := time.Now().Add(tc.remaining).Add(-tc.duration)
			plan := &model.SubscriptionPlan{Constraints: []model.PlanConstraint{{
				Kind:         model.ConstraintRollingWindow,
				Label:        "fenêtre",
				Duration:     model.PlanDuration(tc.duration),
				WindowAnchor: &anchor,
			}}}
			var buf bytes.Buffer
			if err := component.SubscriptionPlanEditor(plan, false, nil).Render(context.Background(), &buf); err != nil {
				t.Fatal(err)
			}
			input := resetInInput.FindString(buf.String())
			m := inputValue.FindStringSubmatch(input)
			if m == nil || m[1] == "" {
				t.Fatalf("no countdown rendered in %q", input)
			}
			if _, err := computeWindowAnchor(m[1], tc.duration); err != nil {
				t.Fatalf("countdown %q rendered by the editor is refused: %v", m[1], err)
			}
		})
	}
}
