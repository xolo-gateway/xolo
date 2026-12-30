package component

import (
	"fmt"
	"strconv"

	"github.com/xolo-gateway/xolo/internal/core/model"
)

// The model form shows each field as posted when it is rendered back after a
// refusal (vmodel.Submitted), so that fixing one value does not mean typing
// the others again; otherwise as stored, empty on a creation.

// modelFormValue is the value of a text, number or select field of the model
// form.
func modelFormValue(vmodel ModelFormVModel, name string) string {
	if vmodel.Submitted != nil {
		return vmodel.Submitted.Get(name)
	}
	m := vmodel.Model
	switch name {
	case "tokens_per_sec_high":
		return formatThroughput(minThroughput(vmodel))
	case "tokens_per_sec_low":
		return formatThroughput(maxThroughput(vmodel))
	case "api_type":
		return modelAPIType(m)
	case "api_base_url":
		return modelBaseURL(m)
	}
	if vmodel.IsNew || m == nil {
		if name == "token_limit_interval_unit" {
			return "s"
		}
		return ""
	}
	cfg := m.TokenLimitConfig()
	switch name {
	case "proxy_name":
		return m.ProxyName()
	case "real_model":
		return m.RealModel()
	case "description":
		return m.Description()
	case "context_window":
		return fmtInt(m.ContextWindow())
	case "output_window":
		return fmtInt(m.OutputWindow())
	case "prompt_cost":
		return formatCostField(m.PromptCostPer1KTokens())
	case "cached_prompt_cost":
		return formatCostField(m.CachedPromptCostPer1KTokens())
	case "cache_write_prompt_cost":
		// Left empty when it is the prompt price, which it then follows.
		if m.CacheWritePromptCostPer1KTokens() == m.PromptCostPer1KTokens() {
			return ""
		}
		return formatCostField(m.CacheWritePromptCostPer1KTokens())
	case "completion_cost":
		return formatCostField(m.CompletionCostPer1KTokens())
	case "active_params":
		return formatActiveParamsBillions(m.ActiveParams())
	case "token_limit_max_tokens":
		if cfg != nil {
			return fmt.Sprintf("%d", cfg.MaxTokens)
		}
	case "token_limit_interval_value":
		if cfg != nil {
			return durationValue(cfg.Interval)
		}
	case "token_limit_interval_unit":
		if cfg != nil {
			return durationUnit(cfg.Interval)
		}
		return "s"
	}
	return ""
}

// modelFormChecked is the state of a switch of the model form.
func modelFormChecked(vmodel ModelFormVModel, name string) bool {
	if vmodel.Submitted != nil {
		return vmodel.Submitted.Get(name) == "on"
	}
	m := vmodel.Model
	// A model is on the API unless taken off it, a new one included.
	if name == "published" {
		return m == nil || m.Published()
	}
	if vmodel.IsNew || m == nil {
		return false
	}
	switch name {
	case "enabled":
		return m.Enabled()
	case "cap_tools":
		return m.Capabilities().Tools
	case "cap_vision":
		return m.Capabilities().Vision
	case "cap_reasoning":
		return m.Capabilities().Reasoning
	case "cap_audio":
		return m.Capabilities().Audio
	case "token_limit_enabled":
		cfg := m.TokenLimitConfig()
		return cfg != nil && cfg.Enabled
	}
	return false
}

// modelFormKind is the kind the model form selects.
func modelFormKind(vmodel ModelFormVModel) model.ModelKind {
	if v := vmodel.Submitted.Get("kind"); v != "" {
		return model.ModelKind(v)
	}
	return modelKind(vmodel.Model, vmodel.Provider)
}

// modelFormExtraBodyRows are the rows of the extra body editor, in the order
// they were posted.
func modelFormExtraBodyRows(vmodel ModelFormVModel) []ExtraBodyRow {
	if vmodel.Submitted == nil {
		return extraBodyRows(vmodel.Model)
	}
	count, _ := strconv.Atoi(vmodel.Submitted.Get("extra_body_count"))
	var rows []ExtraBodyRow
	for i := range min(max(count, 0), maxRedisplayedRows) {
		prefix := fmt.Sprintf("extra_body_k%d_", i)
		row := ExtraBodyRow{Key: vmodel.Submitted.Get(prefix + "key"), Value: vmodel.Submitted.Get(prefix + "value")}
		if row.Key != "" || row.Value != "" {
			rows = append(rows, row)
		}
	}
	return rows
}

// maxRedisplayedRows bounds the rows a posted count makes the form render.
const maxRedisplayedRows = 256

func formatThroughput(v float64) string {
	if v <= 0 {
		return ""
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}
