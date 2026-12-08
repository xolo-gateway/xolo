package main

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/xolo-gateway/xolo/pkg/pluginsdk/proto"
)

// The script reads the allowed request headers in ctx.headers, by canonical
// name, and finds the others undefined.
func TestPreRequest_ExposesHeaders(t *testing.T) {
	script := `export func(ctx) {
	return {outputs: {project: ctx.headers["X-Xolo-Project"], auth: is_undefined(ctx.headers["Authorization"])}}
}`
	config, _ := json.Marshal(Config{
		Script:  script,
		Outputs: []PortDef{{Name: "project", PortType: "string"}, {Name: "auth", PortType: "boolean"}},
	})

	for name, tc := range map[string]struct {
		headers string
		want    string
	}{
		"allowed header": {`{"X-Xolo-Project":"xolo-gateway/xolo"}`, `{"auth":true,"project":"xolo-gateway/xolo"}`},
		"no header":      {"", `{"auth":true,"project":null}`},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := (&Plugin{}).PreRequest(context.Background(), &proto.PreRequestInput{
				Ctx:   &proto.RequestContext{ConfigJson: string(config), HeadersJson: tc.headers},
				Model: `{"model":"m","messages":[]}`,
			})
			if err != nil {
				t.Fatalf("PreRequest: %v", err)
			}
			if out.GetOutputsJson() != tc.want {
				t.Fatalf("outputs = %s, want %s", out.GetOutputsJson(), tc.want)
			}
		})
	}
}
