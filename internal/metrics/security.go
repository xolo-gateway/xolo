package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	NameAuthFailures        = "auth_failures_total"
	NameAuthUnavailable     = "auth_unavailable_total"
	NameRateLimitRejections = "rate_limit_rejections_total"
)

var AuthFailures = promauto.NewCounter(
	prometheus.CounterOpts{
		Name:      NameAuthFailures,
		Help:      "Total number of authentication failures",
		Namespace: Namespace,
	},
)

// AuthUnavailable counts the requests answered 503 because a credential they
// carried could not be checked, its identity provider having failed.
var AuthUnavailable = promauto.NewCounter(
	prometheus.CounterOpts{
		Name:      NameAuthUnavailable,
		Help:      "Total number of requests whose credential could not be checked",
		Namespace: Namespace,
	},
)

var RateLimitRejections = promauto.NewCounter(
	prometheus.CounterOpts{
		Name:      NameRateLimitRejections,
		Help:      "Total number of requests rejected by the rate limiter",
		Namespace: Namespace,
	},
)
