package component

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

// The button calls the model by a name the gateway accepts from the user, and
// tells why when it would refuse them.
func TestModelTrial(t *testing.T) {
	org := model.NewOrganization("tenant", "acme", "Acme", "")
	owner := rbac.OwnerPermissionSet()
	newModel := func(change func(*model.BaseLLMModel)) model.LLMModel {
		m := model.NewLLMModel("", org.ID(), "large", "large-latest", "", 0, 0)
		m.SetEnabled(true)
		m.SetPublished(true)
		if change != nil {
			change(m)
		}
		return m
	}
	plain := newModel(nil)
	team := rbac.PermissionSet{}.WithTeams([]rbac.TeamAccess{{
		TeamID: "team",
		Slug:   "analysts",
		Grants: []rbac.ModelGrant{{Kind: rbac.ModelKindLLM, ModelID: string(plain.ID())}},
	}})

	tests := []struct {
		name        string
		model       model.LLMModel
		perms       rbac.PermissionSet
		virtualOnly bool
		inactive    bool
		permsErr    error
		visitor     bool
		want        string
		blocked     string
		absent      bool
	}{
		{name: "whole organization", model: plain, perms: owner, want: "acme/large"},
		{name: "through a team", model: plain, perms: team, want: "acme/analysts/large"},
		{name: "not granted", model: plain, blocked: "Vos rôles"},
		{name: "platform administrator visiting", model: plain, perms: owner, visitor: true, blocked: "pas membre"},
		{name: "disabled", model: newModel(func(m *model.BaseLLMModel) { m.SetEnabled(false) }), perms: owner, blocked: "Activez"},
		{name: "unpublished", model: newModel(func(m *model.BaseLLMModel) { m.SetPublished(false) }), perms: owner, blocked: "pas publié"},
		{name: "virtual models only", model: plain, perms: owner, virtualOnly: true, blocked: "modèles virtuels"},
		{name: "provider disabled", model: plain, perms: owner, inactive: true, blocked: "fournisseur"},
		{name: "permissions unreadable", model: plain, permsErr: errors.New("store down"), absent: true},
		{name: "embeddings", model: newModel(func(m *model.BaseLLMModel) { m.SetKind(model.ModelKindEmbeddings) }), perms: owner, absent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := httpCtx.SetBaseURL(context.Background(), "http://xolo.test/base")
			ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) { return tt.perms, tt.permsErr })
			ctx = httpCtx.SetTenantSettingsResolver(ctx, func(context.Context) (model.TenantSettings, error) {
				return model.TenantSettings{VirtualModelsOnly: tt.virtualOnly}, nil
			})
			member := model.NewMembership("user", org.ID())
			if tt.visitor {
				member = model.NewMembership("user", "another")
			}
			ctx = httpCtx.SetMemberships(ctx, []model.Membership{member})
			p := model.NewProvider(org.ID(), "Example", "openai", "https://api.example.com/v1", "key", "EUR")
			p.SetActive(!tt.inactive)
			trial, ok := modelTrial(ctx, org, p, tt.model)
			if ok == tt.absent {
				t.Fatalf("offered = %t, want %t", ok, !tt.absent)
			}
			if tt.absent {
				return
			}
			if trial.Name != tt.want || (trial.Blocked != "") != (tt.blocked != "") || !strings.Contains(trial.Blocked, tt.blocked) {
				t.Errorf("trial = %+v, want name %q and blocked %q", trial, tt.want, tt.blocked)
			}
			var b strings.Builder
			if err := common.TryModelButton(trial).Render(ctx, &b); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(b.String(), `data-try-model="`+tt.want+`"`); got != (tt.blocked == "") {
				t.Errorf("model named = %t in %s", got, b.String())
			}
			if tt.blocked != "" && strings.Contains(b.String(), "data-try-model") {
				t.Errorf("a blocked button names a model: %s", b.String())
			}
		})
	}
}
