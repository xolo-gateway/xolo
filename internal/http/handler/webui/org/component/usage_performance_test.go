package component

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/xolo-gateway/xolo/internal/core/port"
	common "github.com/xolo-gateway/xolo/internal/http/handler/webui/common/component"
)

func renderPerformance(t *testing.T, perf UsagePerformance) string {
	t.Helper()
	var b strings.Builder
	if err := UsagePerformanceSection(perf).Render(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// A failed read says so, an untimed period says its latency was not
// measured, and only a period without calls says no request reached a
// provider.
func TestUsagePerformanceEmptyStates(t *testing.T) {
	const (
		unreadable = "Lecture des performances impossible"
		untimed    = "Latence non mesurée"
		noTraffic  = "Aucune requête n&#39;a atteint de fournisseur"
	)
	since := time.Now().AddDate(0, 0, -2)

	failed := renderPerformance(t, UsagePerformance{})
	if !strings.Contains(failed, unreadable) || strings.Contains(failed, noTraffic) {
		t.Error("failed reads are not told apart from an idle period")
	}
	if strings.Contains(failed, "aucun appel à un fournisseur") {
		t.Error("a failed total read reads as no call")
	}

	untimedDay := []port.Performance{{Key: time.Now().Format("2006-01-02"), Requests: 3}}
	rows := []PerformanceRow{{Name: "gpt", Performance: port.Performance{Key: "m", Requests: 3}}}
	page := renderPerformance(t, UsagePerformance{
		Total: port.Performance{Requests: 3}, TotalRead: true, SeriesRead: true, ByModelRead: true, ByProviderRead: true,
		Series:  common.BuildPerformanceSeries(context.Background(), untimedDay, since, time.Now(), "7d"),
		ByModel: rows, ByProvider: rows,
	})
	if !strings.Contains(page, untimed) {
		t.Error("an untimed period does not say its latency was not measured")
	}
	// Its calls are listed, their p95 unknown: nothing says no request
	// reached a provider.
	if strings.Contains(page, noTraffic) {
		t.Error("an untimed period says no request reached a provider")
	}

	idle := renderPerformance(t, UsagePerformance{
		TotalRead: true, SeriesRead: true, ByModelRead: true, ByProviderRead: true,
		Series: common.BuildPerformanceSeries(context.Background(), nil, since, time.Now(), "7d"),
	})
	if !strings.Contains(idle, noTraffic) || strings.Contains(idle, unreadable) || strings.Contains(idle, untimed) {
		t.Error("an idle period does not say no request reached a provider")
	}
}
