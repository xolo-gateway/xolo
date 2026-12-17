//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestApplicationToken_ListsOrgModels is the regression test for
// https://github.com/xolo-gateway/xolo/issues/48.
//
// Before the fix, an application's shadow user had no org membership, so
// GET /api/v1/models returned 200 {"data": []}. The application token
// happily proxied against the same models — only the catalogue was empty.
//
// This test exercises the full chain that #48 lived in:
//
//   - token authenticator (`internal/http/middleware/authn/token/login.go`)
//     stamps OrgID on authn.User for application tokens;
//   - bridge middleware (`internal/http/middleware/bridge/middleware.go`)
//     creates the application's shadow user;
//   - memberships middleware installs the application-aware resolver;
//   - handleModels (`internal/http/handler/api/models.go`) scopes by
//     authn.User.OrgID.
//
// A regression that drops OrgID from getUserFromToken, or that skips the
// authn-OrgID fast path, fails this test even though it might still pass
// hand-rolled unit tests that build the request context directly.
func TestApplicationToken_ListsOrgModels(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, env.baseURL+"/api/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokenAppAcmeCI)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/v1/models: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	if len(body.Data) == 0 {
		t.Fatalf("regression of #48: GET /api/v1/models with application token returned an empty catalogue")
	}

	// The application's org is acme; the catalog should list at least one
	// acme-scoped model. We do not pin a specific name because the seed
	// evolves, but the org prefix must match.
	foundAcme := false
	for _, m := range body.Data {
		if strings.HasPrefix(m.ID, "acme/") {
			foundAcme = true
			break
		}
	}
	if !foundAcme {
		t.Fatalf("expected at least one 'acme/...' model in the catalogue, got %v", body.Data)
	}
}

// TestUnusableModelIsNotFound is the regression test for #277: a model the
// caller can not use, whether unknown or of another organization, answered
// 500 "could not resolve the model", which clients retry as a gateway
// failure. It answers one and the same 404 in the OpenAI shape, and a
// malformed name a 400.
func TestUnusableModelIsNotFound(t *testing.T) {
	for _, name := range []string{"acme/e2e-nosuch", "globex/claude-sonnet"} {
		res := chat(t, tokenAlice, name, "hi")
		if res.Status != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 404; body = %s", name, res.Status, res.Body)
		}
		var body struct {
			Error struct {
				Type    string `json:"type"`
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(res.Body), &body); err != nil {
			t.Fatalf("%s: decode %s: %v", name, res.Body, err)
		}
		if body.Error.Type != "invalid_request_error" || body.Error.Code != "model_not_found" ||
			body.Error.Message != "The model `"+name+"` does not exist or you do not have access to it." {
			t.Errorf("%s: error = %+v", name, body.Error)
		}
	}
	if res := chat(t, tokenAlice, "e2e-fast", "hi"); res.Status != http.StatusBadRequest {
		t.Errorf("malformed name: status = %d, want 400; body = %s", res.Status, res.Body)
	}
}

// TestApplicationToken_ListsOrgModelsInPersonalPipelinePicker is the
// regression test for https://github.com/xolo-gateway/xolo/issues/84, the
// counterpart of TestApplicationToken_ListsOrgModels for the model picker of
// the personal pipeline editor: it resolved its organizations from the
// memberships alone, which an application's shadow user has none of, and
// offered no model of the application's organization.
func TestApplicationToken_ListsOrgModelsInPersonalPipelinePicker(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, env.baseURL+"/api/personal-models/pipeline-models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tokenAppAcmeCI)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET /api/personal-models/pipeline-models: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var options []struct {
		ProxyName string `json:"proxyName"`
		Kind      string `json:"kind"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&options); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	// The application's org is acme; as for the catalogue, no specific name
	// is pinned, only the org prefix of a model of the organization.
	for _, o := range options {
		if o.Kind == "model" && strings.HasPrefix(o.ProxyName, "acme/") {
			return
		}
	}
	t.Fatalf("regression of #84: expected at least one 'acme/...' model in the personal pipeline picker of an application token, got %v", options)
}
