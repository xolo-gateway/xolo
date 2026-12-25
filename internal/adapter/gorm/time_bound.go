package gorm

import (
	"time"

	"gorm.io/gorm"
)

// startBoundLayout is RFC 3339 without the time zone.
const startBoundLayout = "2006-01-02T15:04:05.999999999"

// startBound returns t as the bound of a created_at >= ? or created_at < ?
// condition, on the tables whose rows are created at the server's local time:
// usage_records, usage_traces, request_failures and events.
//
// SQLite stores times as RFC 3339 text and compares them as text. The
// fraction of a second is only written when there is one, and "." sorts
// before the "Z" of UTC: "00:00:00.5Z" comes before "00:00:00Z", so with the
// server in UTC a bound at midnight put the first second of the day in the
// day before (#413). Without its time zone, a bound on a whole second sorts
// before every row of that second, whichever zone the rows carry.
//
// It does not suit <= nor >: the row created at t exactly sorts after it.
func startBound(db *gorm.DB, t time.Time) any {
	if !isSQLite(db) {
		return t
	}
	return t.In(time.Local).Format(startBoundLayout)
}

// createdUntil keeps the rows created at t or before, on the tables
// startBound lists.
func createdUntil(query *gorm.DB, t time.Time) *gorm.DB {
	if !isSQLite(query) {
		return query.Where("created_at <= ?", t)
	}
	// The first condition is wider than the second, and bounds the index.
	t = t.In(time.Local)
	return query.Where("created_at <= ? AND (created_at < ? OR created_at = ?)", t, startBound(query, t), t)
}
