package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/core/port"
	"github.com/xolo-gateway/xolo/internal/core/rbac"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
)

// placementStore keeps the pipelines of one organization and one member in
// memory, for the plugin node conflict checks.
type placementStore struct {
	port.OrgStore
	port.VirtualModelStore
	port.MiddlewareStore
	port.PersonalVirtualModelStore
	port.SecretStore
	org  model.Organization
	vms  []model.VirtualModel
	mws  []model.Middleware
	pvms []model.PersonalVirtualModel
	// pruned lists the (scope, plugin, node) whose secrets were deleted.
	pruned [][3]string
	// listErr fails the lists, to tell whether a write listed the pipelines.
	listErr error
}

func (s *placementStore) GetOrgBySlug(_ context.Context, tenant model.TenantID, slug string) (model.Organization, error) {
	if s.org.TenantID() != tenant || s.org.Slug() != slug {
		return nil, port.ErrNotFound
	}
	return s.org, nil
}

func (s *placementStore) ListVirtualModels(context.Context, model.OrgID) ([]model.VirtualModel, error) {
	return s.vms, s.listErr
}

func (s *placementStore) GetVirtualModelByID(_ context.Context, id model.VirtualModelID) (model.VirtualModel, error) {
	for _, vm := range s.vms {
		if vm.ID() == id {
			return vm, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *placementStore) CreateVirtualModel(_ context.Context, vm model.VirtualModel) error {
	for _, other := range s.vms {
		if other.Name() == vm.Name() {
			return port.ErrAlreadyExists
		}
	}
	s.vms = append(s.vms, vm)
	return nil
}

func (s *placementStore) SaveVirtualModel(context.Context, model.VirtualModel) error { return nil }

func (s *placementStore) ListMiddlewares(context.Context, model.OrgID) ([]model.Middleware, error) {
	return s.mws, s.listErr
}

func (s *placementStore) GetMiddlewareByID(_ context.Context, id model.MiddlewareID) (model.Middleware, error) {
	for _, mw := range s.mws {
		if mw.ID() == id {
			return mw, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *placementStore) SaveMiddleware(context.Context, model.Middleware) error { return nil }

func (s *placementStore) ListPersonalVirtualModels(context.Context, model.UserID) ([]model.PersonalVirtualModel, error) {
	return s.pvms, s.listErr
}

func (s *placementStore) GetPersonalVirtualModelByID(_ context.Context, id model.PersonalVirtualModelID) (model.PersonalVirtualModel, error) {
	for _, vm := range s.pvms {
		if vm.ID() == id {
			return vm, nil
		}
	}
	return nil, port.ErrNotFound
}

func (s *placementStore) CreatePersonalVirtualModel(_ context.Context, vm model.PersonalVirtualModel) error {
	for _, other := range s.pvms {
		if other.Name() == vm.Name() {
			return port.ErrAlreadyExists
		}
	}
	s.pvms = append(s.pvms, vm)
	return nil
}

func (s *placementStore) SavePersonalVirtualModel(context.Context, model.PersonalVirtualModel) error {
	return nil
}

func (s *placementStore) DeleteAllForNode(_ context.Context, scope, plugin, node string) error {
	s.pruned = append(s.pruned, [3]string{scope, plugin, node})
	return nil
}

// guardGraph is a pipeline holding one plugin node, guard, of deviance-guard.
func guardGraph() *model.PipelineGraph {
	return &model.PipelineGraph{
		Nodes: []model.PipelineNode{
			{ID: "gen", Type: model.NodeTypeGenerator},
			{ID: "guard", Type: model.NodeTypePlugin, Data: []byte(`{"pluginName":"deviance-guard"}`)},
		},
		Edges: []model.PipelineEdge{{ID: "e1", Source: "gen", SourcePort: "request", Target: "guard", TargetPort: "request"}},
	}
}

const guardGraphJSON = `{"nodes":[{"id":"gen","type":"generator"},{"id":"guard","type":"plugin","data":{"pluginName":"deviance-guard"}}],"edges":[{"id":"e1","source":"gen","sourcePort":"request","target":"guard","targetPort":"request"}]}`

type placementFixture struct {
	store  *placementStore
	tenant model.Tenant
	user   model.User
	h      *Handler
}

func newPlacementFixture() *placementFixture {
	tenant := model.NewTenant("tenant", "Tenant", "")
	store := &placementStore{org: model.NewOrganization(tenant.ID(), "org", "Org", "")}
	user := model.NewUser(tenant.ID(), "test", "user", "u@test", "User", true, "user")
	return &placementFixture{
		store:  store,
		tenant: tenant,
		user:   user,
		h:      NewHandler(nil, store, store, store, store, store, nil, nil),
	}
}

func (f *placementFixture) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx := httpCtx.SetTenant(httpCtx.SetUser(req.Context(), f.user), f.tenant)
	ctx = httpCtx.SetPermissionResolver(ctx, func(context.Context, model.OrgID) (rbac.PermissionSet, error) {
		return rbac.NewPermissionSet([]string{string(rbac.PermVirtualModelsWrite), string(rbac.PermMiddlewaresWrite)}, nil), nil
	})
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// assertConflict checks a 409 naming the node, its plugin and the pipeline
// that already places it.
func assertConflict(t *testing.T, rec *httptest.ResponseRecorder, pipeline string) {
	t.Helper()
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp pluginNodeConflictResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if e := resp.Error; e.Type != "plugin_node_conflict" || e.Node != "guard" || e.Plugin != "deviance-guard" || e.Pipeline != pipeline {
		t.Fatalf("unexpected conflict: %+v", e)
	}
}

// Saving a graph whose plugin node another pipeline of the organization
// places is refused, whatever the family of either; the pipeline's own nodes
// are not a conflict.
func TestPluginNodeConflict_OrgGraphWrites(t *testing.T) {
	for _, target := range []string{"virtual-model", "middleware"} {
		t.Run(target, func(t *testing.T) {
			f := newPlacementFixture()
			vm := model.NewVirtualModel(f.store.org.ID(), "first", "")
			vm.SetGraph(guardGraph())
			mw := model.NewMiddleware(f.store.org.ID(), "second", "")
			f.store.vms, f.store.mws = []model.VirtualModel{vm}, []model.Middleware{mw}

			path, holder := "/api/orgs/org/middlewares/"+string(mw.ID()), "first"
			if target == "virtual-model" {
				// The virtual model saves its own nodes again: no conflict
				// until the middleware places them too.
				if rec := f.do(t, http.MethodPut, "/api/orgs/org/virtual-models/"+string(vm.ID()), `{"graph":`+guardGraphJSON+`}`); rec.Code != http.StatusOK {
					t.Fatalf("saving its own nodes: %d %s", rec.Code, rec.Body.String())
				}
				vm.SetGraph(nil)
				mw.SetGraph(guardGraph())
				path, holder = "/api/orgs/org/virtual-models/"+string(vm.ID()), "second"
			}

			assertConflict(t, f.do(t, http.MethodPut, path, `{"graph":`+guardGraphJSON+`}`), holder)
		})
	}
}

// Creating a virtual model with a plugin node already placed is refused.
func TestPluginNodeConflict_CreateVirtualModel(t *testing.T) {
	f := newPlacementFixture()
	mw := model.NewMiddleware(f.store.org.ID(), "guarded", "")
	mw.SetGraph(guardGraph())
	f.store.mws = []model.Middleware{mw}

	assertConflict(t, f.do(t, http.MethodPost, "/api/orgs/org/virtual-models", `{"name":"copy","graph":`+guardGraphJSON+`}`), "guarded")
	if len(f.store.vms) != 0 {
		t.Fatal("nothing must be created")
	}
}

// Importing a bundle twice gives the second pipeline plugin nodes of its own,
// edges following, and leaves the first untouched; the same holds for a
// member's personal virtual models.
func TestPluginNodeConflict_ImportReassigns(t *testing.T) {
	bundle := `{"version":"1","name":"guarded","graph":` + guardGraphJSON + `}`
	for _, tc := range []struct {
		name, path string
		graphs     func(*placementStore) []*model.PipelineGraph
	}{
		{"virtual model", "/api/orgs/org/virtual-models/import", func(s *placementStore) []*model.PipelineGraph {
			var out []*model.PipelineGraph
			for _, vm := range s.vms {
				out = append(out, vm.Graph())
			}
			return out
		}},
		{"personal virtual model", "/api/personal-models/import", func(s *placementStore) []*model.PipelineGraph {
			var out []*model.PipelineGraph
			for _, vm := range s.pvms {
				out = append(out, vm.Graph())
			}
			return out
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPlacementFixture()
			for range 2 {
				if rec := f.do(t, http.MethodPost, tc.path, bundle); rec.Code != http.StatusCreated {
					t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
				}
			}
			graphs := tc.graphs(f.store)
			if len(graphs) != 2 {
				t.Fatalf("expected two pipelines, got %d", len(graphs))
			}
			if graphs[0].Nodes[1].ID != "guard" {
				t.Errorf("the first import must keep the bundle's IDs, got %q", graphs[0].Nodes[1].ID)
			}
			renamed := graphs[1].Nodes[1].ID
			if renamed == "guard" || !strings.HasPrefix(renamed, "node-") {
				t.Errorf("the second import must get a node of its own, got %q", renamed)
			}
			if e := graphs[1].Edges[0]; e.Source != "gen" || e.Target != renamed {
				t.Errorf("the edge must follow the renamed node, got %+v", e)
			}
			if c := model.FindPluginPlacementConflict(graphs[1], []model.NamedGraph{{Name: "first", Graph: graphs[0]}}); c != nil {
				t.Errorf("the pipelines still conflict: %v", c)
			}
		})
	}
}

// A member's personal virtual models share the member's scope: saving one with
// a plugin node another places is refused. The organization's pipelines are
// another scope and do not count.
func TestPluginNodeConflict_PersonalGraphWrites(t *testing.T) {
	f := newPlacementFixture()
	first := model.NewPersonalVirtualModel(f.user.ID(), "first", "")
	first.SetGraph(guardGraph())
	second := model.NewPersonalVirtualModel(f.user.ID(), "second", "")
	f.store.pvms = []model.PersonalVirtualModel{first, second}
	orgVM := model.NewVirtualModel(f.store.org.ID(), "org", "")
	orgVM.SetGraph(guardGraph())
	f.store.vms = []model.VirtualModel{orgVM}

	if rec := f.do(t, http.MethodPut, "/api/personal-models/"+string(first.ID()), `{"graph":`+guardGraphJSON+`}`); rec.Code != http.StatusOK {
		t.Fatalf("saving its own nodes: %d %s", rec.Code, rec.Body.String())
	}
	assertConflict(t, f.do(t, http.MethodPut, "/api/personal-models/"+string(second.ID()), `{"graph":`+guardGraphJSON+`}`), "first")
	assertConflict(t, f.do(t, http.MethodPost, "/api/personal-models", `{"name":"third","graph":`+guardGraphJSON+`}`), "first")
	if len(f.store.pruned) != 0 {
		t.Errorf("a refused save must prune nothing, got %v", f.store.pruned)
	}
}

// A virtual model and a middleware may share an ID, chosen by the Provisionning
// API's client: the write of either compares with the other.
func TestPluginNodeConflict_SharedIDAcrossFamilies(t *testing.T) {
	for _, target := range []string{"virtual-model", "middleware"} {
		t.Run(target, func(t *testing.T) {
			f := newPlacementFixture()
			vm := model.NewVirtualModel(f.store.org.ID(), "vm", "")
			mw := model.NewMiddleware(f.store.org.ID(), "mw", "")
			mw.SetID(model.MiddlewareID(vm.ID()))
			f.store.vms, f.store.mws = []model.VirtualModel{vm}, []model.Middleware{mw}

			path, holder := "/api/orgs/org/middlewares/"+string(mw.ID()), "vm"
			vm.SetGraph(guardGraph())
			if target == "virtual-model" {
				vm.SetGraph(nil)
				mw.SetGraph(guardGraph())
				path, holder = "/api/orgs/org/virtual-models/"+string(vm.ID()), "mw"
			}
			assertConflict(t, f.do(t, http.MethodPut, path, `{"graph":`+guardGraphJSON+`}`), holder)
		})
	}
}

// A conflict the pipeline already had is not refused: the pipeline stays
// savable, and nothing pushes the operator to remove the node, which would
// prune the secrets the other pipeline still uses.
func TestPluginNodeConflict_ExistingConflictTolerated(t *testing.T) {
	f := newPlacementFixture()
	vm := model.NewVirtualModel(f.store.org.ID(), "vm", "")
	vm.SetGraph(guardGraph())
	mw := model.NewMiddleware(f.store.org.ID(), "mw", "")
	mw.SetGraph(guardGraph())
	f.store.vms, f.store.mws = []model.VirtualModel{vm}, []model.Middleware{mw}

	if rec := f.do(t, http.MethodPut, "/api/orgs/org/virtual-models/"+string(vm.ID()), `{"description":"edited","graph":`+guardGraphJSON+`}`); rec.Code != http.StatusOK {
		t.Fatalf("expected the existing conflict tolerated, got %d %s", rec.Code, rec.Body.String())
	}
}

// A write adding no plugin node lists no pipeline: it costs nothing more and
// cannot fail on the lists.
func TestPluginNodeConflict_NoAddedPluginNodeListsNothing(t *testing.T) {
	f := newPlacementFixture()
	vm := model.NewVirtualModel(f.store.org.ID(), "vm", "")
	vm.SetGraph(guardGraph())
	f.store.vms = []model.VirtualModel{vm}
	pvm := model.NewPersonalVirtualModel(f.user.ID(), "pvm", "")
	pvm.SetGraph(guardGraph())
	f.store.pvms = []model.PersonalVirtualModel{pvm}
	f.store.listErr = errors.New("list failed")

	for _, path := range []string{"/api/orgs/org/virtual-models/" + string(vm.ID()), "/api/personal-models/" + string(pvm.ID())} {
		if rec := f.do(t, http.MethodPut, path, `{"graph":`+guardGraphJSON+`}`); rec.Code != http.StatusOK {
			t.Errorf("%s: expected 200 without listing, got %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := f.do(t, http.MethodPost, "/api/orgs/org/virtual-models/import", `{"version":"1","name":"plain","graph":{"nodes":[{"id":"gen","type":"generator"}]}}`); rec.Code != http.StatusCreated {
		t.Errorf("import without plugin node: expected 201 without listing, got %d %s", rec.Code, rec.Body.String())
	}
}

// A write without a graph keeps the stored one, like the description: storing
// nothing would prune every plugin secret of the graph, which other pipelines
// of the scope may share.
func TestPipelineUpdateWithoutGraphKeepsIt(t *testing.T) {
	f := newPlacementFixture()
	vm := model.NewVirtualModel(f.store.org.ID(), "vm", "")
	vm.SetGraph(guardGraph())
	f.store.vms = []model.VirtualModel{vm}
	pvm := model.NewPersonalVirtualModel(f.user.ID(), "pvm", "")
	pvm.SetGraph(guardGraph())
	f.store.pvms = []model.PersonalVirtualModel{pvm}

	for path, graph := range map[string]func() *model.PipelineGraph{
		"/api/orgs/org/virtual-models/" + string(vm.ID()): vm.Graph,
		"/api/personal-models/" + string(pvm.ID()):        pvm.Graph,
	} {
		if rec := f.do(t, http.MethodPut, path, `{"description":"edited"}`); rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		if g := graph(); g == nil || len(g.Nodes) != 2 {
			t.Errorf("%s: expected the graph kept, got %+v", path, g)
		}
	}
	if len(f.store.pruned) != 0 {
		t.Errorf("expected nothing pruned, got %v", f.store.pruned)
	}
}
