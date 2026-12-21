package org

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/bornholm/genai/llm"
	"github.com/bornholm/genai/llm/provider"
	"github.com/bornholm/go-x/slogx"
	"github.com/pkg/errors"
	xologenai "github.com/xolo-gateway/xolo/internal/adapter/genai"
	"github.com/xolo-gateway/xolo/internal/catalog"
	"github.com/xolo-gateway/xolo/internal/core/model"
	"github.com/xolo-gateway/xolo/internal/crypto"
	httpCtx "github.com/xolo-gateway/xolo/internal/http/context"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
	"github.com/xolo-gateway/xolo/internal/http/handler/webui/org/component"
	"github.com/xolo-gateway/xolo/internal/i18n"
)

// modelDiscoveryTimeout bounds the call to the provider's model list, so a
// silent upstream does not hold the admin page.
const modelDiscoveryTimeout = 30 * time.Second

// newProviderOptions returns the options of the given provider type for one
// capability, filled with the connection settings shared by every provider
// (CommonOptions), headers included. It returns nil when the type has no
// client for that capability.
func newProviderOptions(newOptions func(provider.Name) any, name provider.Name, baseURL, apiKey, modelName string, headers *model.ProviderRequestHeaders) any {
	opts := newOptions(name)
	if opts == nil {
		return nil
	}
	xologenai.SetCommonOptions(opts, baseURL, apiKey, modelName, headers)
	return opts
}

// discoverProviderModels lists the models the provider serves, through its
// own API type and base URL, sorted by ID.
func discoverProviderModels(ctx context.Context, providerType, baseURL, apiKey string, headers *model.ProviderRequestHeaders) ([]llm.ModelInfo, error) {
	name := provider.Name(providerType)
	opts := newProviderOptions(provider.NewDiscoveryProviderOptions, name, baseURL, apiKey, "", headers)
	if opts == nil {
		return nil, errors.New(i18n.T(ctx, "org.errors.model_import.cannot_list", providerType))
	}
	return listProviderModels(ctx, name, opts)
}

// listProviderModels lists the models served by the provider that opts, its
// discovery options, describe.
func listProviderModels(ctx context.Context, name provider.Name, opts any) ([]llm.ModelInfo, error) {
	client, err := provider.Create(ctx, func(o *provider.Options) error {
		o.Discovery = &provider.ResolvedClientOptions{Provider: name, Specific: opts}
		return nil
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	defer closeClient(client)

	discovery, ok := client.(llm.DiscoveryClient)
	if !ok {
		return nil, errors.New(i18n.T(ctx, "org.errors.model_import.cannot_list", string(name)))
	}

	ctx, cancel := context.WithTimeout(ctx, modelDiscoveryTimeout)
	defer cancel()

	models, err := discovery.Models(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}

	sort.Slice(models, func(i, j int) bool { return models[i].ID() < models[j].ID() })
	return models, nil
}

// importCapabilities are the capabilities the catalog declares for the model
// the provider calls id, when the catalog is enabled and knows it. A catalog
// entry without capabilities leaves them all unset, as an unknown model does.
func importCapabilities(c *catalog.Catalog, id, baseURL, providerType string) model.ModelCapabilities {
	if c == nil {
		return model.ModelCapabilities{}
	}
	found, ok := c.Lookup(id, baseURL, providerType)
	if !ok || found.Model == nil || found.Model.Capabilities == nil {
		return model.ModelCapabilities{}
	}
	caps := found.Model.Capabilities
	return model.ModelCapabilities{Tools: caps.Tools, Vision: caps.Vision, Reasoning: caps.Reasoning, Audio: caps.Audio}
}

// importCandidates pairs each discovered model with the model of the
// provider already serving it, if any, and with the capabilities the catalog
// declares for it, when one is given.
func importCandidates(discovered []llm.ModelInfo, existing []model.LLMModel, p model.Provider, c *catalog.Catalog) []component.ModelImportCandidate {
	declared := map[string]string{}
	for _, m := range existing {
		if m.ProviderID() == p.ID() {
			declared[m.RealModel()] = m.ProxyName()
		}
	}

	candidates := make([]component.ModelImportCandidate, 0, len(discovered))
	listed := make(map[string]bool, len(discovered))
	for _, info := range discovered {
		// A model listed twice keeps its first entry, so that the table, the
		// preview and the created model all describe the same one.
		if listed[info.ID()] {
			continue
		}
		listed[info.ID()] = true
		candidates = append(candidates, component.ModelImportCandidate{
			ID:            info.ID(),
			DisplayName:   info.DisplayName(),
			ContextWindow: info.ContextWindow(),
			OutputWindow:  info.MaxOutputTokens(),
			DeclaredAs:    declared[info.ID()],
			Capabilities:  importCapabilities(c, info.ID(), p.BaseURL(), p.Type()),
		})
	}
	return candidates
}

// providerCatalog is what an import works from: the models the provider
// serves, marked with those already declared, and the names the
// organization has already given.
type providerCatalog struct {
	candidates []component.ModelImportCandidate
	names      *orgModelNames
}

// declare records that the candidate id is now declared under proxyName.
func (c *providerCatalog) declare(id, proxyName string) {
	c.names.models[proxyName] = true
	for i := range c.candidates {
		if c.candidates[i].ID == id {
			c.candidates[i].DeclaredAs = proxyName
		}
	}
}

// loadProviderCatalog discovers the provider's models and reads the models
// of the organization. A discovery failure is returned as a message for the
// page, a store failure as an error.
func (h *Handler) loadProviderCatalog(ctx context.Context, org model.Organization, p model.Provider) (*providerCatalog, string, error) {
	apiKey, err := crypto.Decrypt(h.secretKey, p.APIKey())
	if err != nil {
		return nil, "", errors.Wrap(err, "could not decrypt provider API key")
	}

	discovered, err := discoverProviderModels(ctx, p.Type(), p.BaseURL(), apiKey, p.RequestHeaders())
	if err != nil {
		// The error may quote the key, as on the page.
		msg := upstreamErrorMessage(ctx, err, providerSecrets(apiKey, p.BaseURL(), p.RequestHeaders()))
		slog.WarnContext(ctx, "could not list provider models",
			slog.String("provider", string(p.ID())), slog.String("error", msg))
		return nil, i18n.T(ctx, "org.errors.model_import.discovery_failed", msg), nil
	}

	existing, err := h.providerStore.ListLLMModels(ctx, org.ID())
	if err != nil {
		return nil, "", errors.WithStack(err)
	}
	names, err := h.orgModelNames(ctx, org.ID(), existing)
	if err != nil {
		return nil, "", errors.WithStack(err)
	}

	var cat *catalog.Catalog
	if h.catalog != nil {
		c, err := h.catalog.Catalog(ctx)
		if err != nil {
			// A catalog that cannot be read only costs the capabilities: the
			// provider list stays importable, as without a catalog.
			slog.WarnContext(ctx, "could not read the catalog for the model import", slogx.Error(err))
		} else {
			cat = c
		}
	}

	result := &providerCatalog{
		candidates: importCandidates(discovered, existing, p, cat),
		names:      names,
	}
	return result, "", nil
}

// upstreamErrorMessage words an error of the provider for the page and the
// logs: it helps fix a wrong URL or key. It never shows one of the secrets,
// should an upstream echo it.
func upstreamErrorMessage(ctx context.Context, err error, secrets []string) string {
	msg := err.Error()
	// The longest first, so that a secret holding another is masked whole.
	secrets = slices.Clone(secrets)
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range secrets {
		if secret != "" {
			msg = strings.ReplaceAll(msg, secret, i18n.T(ctx, "org.errors.model_import.key_masked"))
		}
	}
	return msg
}

// providerSecrets are what an error of the provider must not show: its API
// key, the credentials of its base URL, and the values of its headers that
// likely carry a credential.
func providerSecrets(apiKey, baseURL string, headers *model.ProviderRequestHeaders) []string {
	secrets := append([]string{apiKey}, headers.CredentialValues()...)
	return append(secrets, baseURLCredentials(baseURL)...)
}

// baseURLCredentials are the credentials of a base URL: its user info as the
// URL writes it, which some SDKs quote in their errors, and its password, or
// its user name without one, as a token may stand there.
//
// A value without a host, such as "user:secret@proxy.local/v1" which the web
// form lets through, is not parsed as user info: what precedes its last "@"
// is taken as such, the way displayHost drops it.
func baseURLCredentials(baseURL string) []string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" {
		return textualCredentials(baseURL)
	}
	if u.User == nil {
		return nil
	}
	credentials := []string{u.User.String()}
	if password, ok := u.User.Password(); ok {
		return append(credentials, password)
	}
	return append(credentials, u.User.Username())
}

// textualCredentials are the credentials of a base URL that does not parse
// with a host: what precedes its last "@", without a scheme, and the part
// after its first ":", or the whole of it without one.
func textualCredentials(baseURL string) []string {
	i := strings.LastIndex(baseURL, "@")
	if i < 0 {
		return nil
	}
	userinfo := baseURL[:i]
	if _, rest, ok := strings.Cut(userinfo, "://"); ok {
		userinfo = rest
	}
	if userinfo == "" {
		return nil
	}
	if _, password, ok := strings.Cut(userinfo, ":"); ok && password != "" {
		return []string{userinfo, password}
	}
	return []string{userinfo}
}

// orgModelNames are the names a new model of the organization cannot take.
// They are read once per request, as a provider may list hundreds of models.
type orgModelNames struct {
	// models are the proxy names of its models, disabled ones included, as
	// the unique index on (org_id, proxy_name) counts them.
	models map[string]bool
	// virtual are the names of its virtual models. The proxy resolves those
	// first, so a model under one of them would never be served.
	virtual map[string]bool
	// teamSlugs are the slugs of its teams, which a proxy name must not
	// start with.
	teamSlugs map[string]bool
}

// orgModelNames reads the names the organization has given, existing being
// its models.
func (h *Handler) orgModelNames(ctx context.Context, orgID model.OrgID, existing []model.LLMModel) (*orgModelNames, error) {
	virtual, err := h.orgVirtualModelNames(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	teamSlugs, err := h.orgTeamSlugs(ctx, orgID)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return &orgModelNames{models: takenProxyNames(existing), virtual: virtual, teamSlugs: teamSlugs}, nil
}

func takenProxyNames(existing []model.LLMModel) map[string]bool {
	taken := make(map[string]bool, len(existing))
	for _, m := range existing {
		taken[m.ProxyName()] = true
	}
	return taken
}

// conflict explains why proxyName cannot name a new model of the
// organization. It is empty when the name is free. The checks are those of
// the model form, made on sets read once.
func (n *orgModelNames) conflict(ctx context.Context, proxyName string) string {
	if n.models[proxyName] {
		return i18n.T(ctx, "org.errors.model_import.name_taken", proxyName)
	}
	if n.virtual[proxyName] {
		return virtualModelConflictMessage(ctx, proxyName)
	}
	// Mirrors service.CheckModelLocalName.
	if segment, _, found := strings.Cut(proxyName, "/"); found && n.teamSlugs[segment] {
		return teamNameConflictMessage(ctx, proxyName)
	}
	return ""
}

// nameCandidates gives each candidate not yet declared the proxy name it
// would be imported under with prefix, and why that name cannot be used, so
// that the page shows a conflict before the import refuses it.
func nameCandidates(ctx context.Context, candidates []component.ModelImportCandidate, names *orgModelNames, prefix string) {
	for i := range candidates {
		c := &candidates[i]
		if c.DeclaredAs != "" {
			c.ProxyName, c.Conflict = "", ""
			continue
		}
		c.ProxyName = prefix + c.ID
		c.Conflict = names.conflict(ctx, c.ProxyName)
	}
}

// prefixError checks the proxy prefix. It returns the message for the page,
// or an empty string.
func prefixError(ctx context.Context, prefix string) string {
	if strings.Contains(prefix, "/") {
		// A slash would read as an organization or team segment of the name.
		return i18n.T(ctx, "org.errors.model_import.prefix_slash")
	}
	return ""
}

// importFormError checks the import form before the provider is asked
// anything. It returns the message for the page, or an empty string.
func importFormError(ctx context.Context, prefix string, selected []string) string {
	if msg := prefixError(ctx, prefix); msg != "" {
		return msg
	}
	if len(selected) == 0 {
		return i18n.T(ctx, "org.errors.model_import.none_selected")
	}
	return ""
}

// uniqueValues returns values without repeats, in their first order.
func uniqueValues(values []string) []string {
	seen := make(map[string]bool, len(values))
	unique := make([]string, 0, len(values))
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			unique = append(unique, v)
		}
	}
	return unique
}

func (h *Handler) getImportModelsPage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, p, err := h.resolveOrgAndProvider(ctx, orgSlug, r.PathValue("providerID"))
	if err != nil {
		writeResourceLookupError(ctx, w, err)
		return
	}

	catalog, discoveryErr, err := h.loadProviderCatalog(ctx, org, p)
	if err != nil {
		slog.ErrorContext(ctx, "could not prepare model import", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	vmodel := h.modelImportVModel(ctx, org, p)
	vmodel.Error = discoveryErr
	if discoveryErr != "" {
		w.WriteHeader(http.StatusBadGateway)
		templ.Handler(component.ModelImportPage(vmodel)).ServeHTTP(w, r)
		return
	}
	nameCandidates(ctx, catalog.candidates, catalog.names, "")
	vmodel.Candidates = catalog.candidates
	templ.Handler(component.ModelImportPage(vmodel)).ServeHTTP(w, r)
}

// previewImportNames renders the proxy names the listed candidates would get
// with the prefix being typed, as out-of-band swaps of their table cells. It
// reads the organization's models only: the provider is not asked again on
// each keystroke.
func (h *Handler) previewImportNames(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	org, _, err := h.resolveOrgAndProvider(ctx, r.PathValue("orgSlug"), r.PathValue("providerID"))
	if err != nil {
		writeResourceLookupError(ctx, w, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}

	// The form lists every row of the table in order, an empty value for a
	// model already declared, so that each index names its row.
	ids := r.Form["candidate"]
	candidates := make([]component.ModelImportCandidate, len(ids))
	for i, id := range ids {
		candidates[i].ID = id
		if id == "" {
			// Its declared name does not matter here: the row has nothing to
			// preview.
			candidates[i].DeclaredAs = "-"
		}
	}

	existing, err := h.providerStore.ListLLMModels(ctx, org.ID())
	if err != nil {
		slog.ErrorContext(ctx, "could not preview import names", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	names, err := h.orgModelNames(ctx, org.ID(), existing)
	if err != nil {
		slog.ErrorContext(ctx, "could not preview import names", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	prefix := strings.TrimSpace(r.FormValue("proxy_prefix"))
	nameCandidates(ctx, candidates, names, prefix)
	// The preview applies the import's own rule on the prefix, so that it
	// never announces names the import would refuse.
	templ.Handler(component.ModelImportProxyNames(candidates, prefixError(ctx, prefix))).ServeHTTP(w, r)
}

func (h *Handler) importModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	orgSlug := r.PathValue("orgSlug")

	org, p, err := h.resolveOrgAndProvider(ctx, orgSlug, r.PathValue("providerID"))
	if err != nil {
		writeResourceLookupError(ctx, w, err)
		return
	}

	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	prefix := strings.TrimSpace(r.FormValue("proxy_prefix"))
	selected := uniqueValues(r.Form["models"])
	formErr := importFormError(ctx, prefix, selected)

	// The list is fetched again rather than trusted from the form: only
	// models the provider serves right now are imported, with the limits it
	// reports. An invalid form still needs it, to show the table again.
	catalog, discoveryErr, err := h.loadProviderCatalog(ctx, org, p)
	if err != nil {
		slog.ErrorContext(ctx, "could not prepare model import", slogx.Error(err))
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	if catalog != nil {
		// A model left out keeps its box checked, for the next attempt.
		for i := range catalog.candidates {
			catalog.candidates[i].Checked = slices.Contains(selected, catalog.candidates[i].ID)
		}
	}

	vmodel := h.modelImportVModel(ctx, org, p)
	vmodel.Prefix = prefix
	if formErr != "" {
		// The form's own mistake comes first: a provider failing at the same
		// time must not hide it. The table then has no list to show, and the
		// page answers like a failed discovery, with the form's message only.
		vmodel.Error = formErr
		if discoveryErr == "" {
			nameCandidates(ctx, catalog.candidates, catalog.names, prefix)
			vmodel.Candidates = catalog.candidates
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		templ.Handler(component.ModelImportPage(vmodel)).ServeHTTP(w, r)
		return
	}
	if discoveryErr != "" {
		vmodel.Error = discoveryErr
		w.WriteHeader(http.StatusBadGateway)
		templ.Handler(component.ModelImportPage(vmodel)).ServeHTTP(w, r)
		return
	}

	imported := 0
	for _, id := range selected {
		skip, err := h.importModel(ctx, org, p, catalog, id, prefix)
		if err != nil {
			slog.ErrorContext(ctx, "could not import model", slog.String("model", id), slogx.Error(err))
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if skip != "" {
			vmodel.Skipped = append(vmodel.Skipped, skip)
			continue
		}
		imported++
	}

	if len(vmodel.Skipped) == 0 {
		http.Redirect(w, r, "/orgs/"+orgSlug+"/admin/providers/"+string(p.ID())+"/models?success=imported", http.StatusSeeOther)
		return
	}

	// Some models were left out: show why, on the list updated with the ones
	// just created, without asking the provider again.
	nameCandidates(ctx, catalog.candidates, catalog.names, prefix)
	vmodel.Imported = imported
	vmodel.Candidates = catalog.candidates
	templ.Handler(component.ModelImportPage(vmodel)).ServeHTTP(w, r)
}

// importModel creates the model id under the given proxy prefix and records
// it in the catalog. It returns why the model was left out, or an empty
// string once created. A model the store fails to create is left out too, so
// that the report says which models of the selection did get through.
func (h *Handler) importModel(ctx context.Context, org model.Organization, p model.Provider, catalog *providerCatalog, id, prefix string) (string, error) {
	var c *component.ModelImportCandidate
	for i := range catalog.candidates {
		if catalog.candidates[i].ID == id {
			c = &catalog.candidates[i]
			break
		}
	}
	if c == nil {
		return i18n.T(ctx, "org.errors.model_import.skip_not_listed", id), nil
	}
	if c.DeclaredAs != "" {
		return i18n.T(ctx, "org.errors.model_import.skip_declared", id, c.DeclaredAs), nil
	}

	proxyName := prefix + id
	if conflict := catalog.names.conflict(ctx, proxyName); conflict != "" {
		return i18n.T(ctx, "org.errors.model_import.skip_conflict", id, conflict), nil
	}

	// Costs stay at zero: the provider's list carries no price, and a price
	// guessed elsewhere would be billed as if it were known. The model starts
	// disabled, so that it is not served unpriced before an admin fills it.
	m := model.NewLLMModel(p.ID(), org.ID(), proxyName, id, c.DisplayName, 0, 0)
	m.SetEnabled(false)
	m.SetContextWindow(c.ContextWindow)
	m.SetOutputWindow(c.OutputWindow)
	m.SetCapabilities(c.Capabilities)
	if err := h.providerStore.CreateLLMModel(ctx, m); err != nil {
		slog.ErrorContext(ctx, "could not create imported model", slog.String("model", id), slogx.Error(err))
		// Another admin may have taken the name since the catalog was read:
		// retrying would then fail the same way. The models are listed rather
		// than looked up by name, as that lookup skips disabled ones.
		existing, lookupErr := h.providerStore.ListLLMModels(ctx, org.ID())
		if lookupErr != nil {
			// The cause stays unknown: a retry is not promised to succeed.
			slog.ErrorContext(ctx, "could not check imported model name", slog.String("model", id), slogx.Error(lookupErr))
			return i18n.T(ctx, "org.errors.model_import.skip_unverified", id, proxyName), nil
		}
		if takenProxyNames(existing)[proxyName] {
			return i18n.T(ctx, "org.errors.model_import.skip_conflict", id, i18n.T(ctx, "org.errors.model_import.name_taken", proxyName)), nil
		}
		return i18n.T(ctx, "org.errors.model_import.skip_failed", id), nil
	}
	catalog.declare(id, proxyName)
	return "", nil
}

func (h *Handler) modelImportVModel(ctx context.Context, org model.Organization, p model.Provider) component.ModelImportVModel {
	orgSlug := org.Slug()
	return component.ModelImportVModel{
		Org:      org,
		Provider: p,
		AppLayoutVModel: common.AppLayoutVModel{
			User:         httpCtx.User(ctx),
			SelectedItem: "org-" + orgSlug + "-providers",
			Context:      common.ContextOrg,
			ContextName:  org.Name(),
			ContextSlug:  orgSlug,
			ContextOrgID: org.ID(),
			Breadcrumbs: []common.BreadcrumbItem{
				{Label: org.Name(), Href: "/orgs/" + orgSlug + "/usage"},
				{Label: i18n.T(ctx, "org.nav.providers"), Href: "/orgs/" + orgSlug + "/admin/providers"},
				{Label: p.Name(), Href: "/orgs/" + orgSlug + "/admin/providers/" + string(p.ID()) + "/models"},
				{Label: i18n.T(ctx, "org.nav.import"), Href: ""},
			},
		},
	}
}

// closeClient releases a client built for a single call: a plugin client
// holds a process.
func closeClient(client any) {
	if c, ok := client.(io.Closer); ok {
		_ = c.Close()
	}
}
