package analytics

import (
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/algorithms"
	"github.com/qwish/backend/internal/middleware"
)

type Handler struct{ db *pgxpool.Pool }

func NewHandler(db *pgxpool.Pool) *Handler { return &Handler{db: db} }

// Trends returns bounded-memory approximations over recent completed attempts.
// GET /api/v1/admin/analytics/trends?hours=24
func (h *Handler) Trends(w http.ResponseWriter, r *http.Request) {
	hours, _ := strconv.Atoi(r.URL.Query().Get("hours"))
	if hours < 1 || hours > 24*90 {
		hours = 24
	}
	rows, err := h.db.Query(r.Context(), `SELECT qa.user_id::text, COALESCE(q.domain,'uncategorized')
		FROM quiz_attempts qa JOIN quizzes q ON q.id=qa.quiz_id
		WHERE qa.status='completed' AND qa.completed_at >= $1`, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer rows.Close()
	nodes := []string{"0", "1", "2", "3", "4", "5", "6", "7"}
	ring := algorithms.NewHashRing(nodes, 64)
	counts := make(map[string]*algorithms.CountMinSketch, len(nodes))
	for _, node := range nodes {
		counts[node] = algorithms.NewCountMinSketch(512, 5)
	}
	top := algorithms.NewSpaceSaving(20)
	uniques := algorithms.NewHyperLogLog(12)
	var events uint64
	for rows.Next() {
		var uid, domain string
		if rows.Scan(&uid, &domain) != nil {
			middleware.InternalError(w)
			return
		}
		events++
		counts[ring.Node(domain)].Add(domain, 1)
		top.Add(domain)
		uniques.Add(uid)
	}
	if rows.Err() != nil {
		middleware.InternalError(w)
		return
	}
	items := top.Top()
	for i := range items {
		items[i].Count = counts[ring.Node(items[i].Key)].Estimate(items[i].Key)
	}
	middleware.JSON(w, http.StatusOK, map[string]any{"window_hours": hours, "attempts": events, "estimated_unique_learners": uniques.Count(), "top_domains": items})
}

type ageGateBucketStat struct {
	AgeBucket string `json:"age_bucket"`
	Outcome   string `json:"outcome"`
	Count     int64  `json:"count"`
}

type ageGateSourceStat struct {
	Source     string `json:"source"`
	Allowed    int64  `json:"allowed"`
	Restricted int64  `json:"restricted"`
}

type ageGateDailyStat struct {
	Date       string `json:"date"`
	Allowed    int64  `json:"allowed"`
	Restricted int64  `json:"restricted"`
}

func resolveAgeGateWindowDays(raw string) int {
	days, _ := strconv.Atoi(raw)
	if days < 1 || days > 365 {
		return 30
	}
	return days
}

// AgeGate returns anonymized pre-entry and sign-up age-gate analytics.
// GET /api/v1/admin/analytics/age-gate?days=30
func (h *Handler) AgeGate(w http.ResponseWriter, r *http.Request) {
	days := resolveAgeGateWindowDays(r.URL.Query().Get("days"))
	since := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour)

	var total, allowed, restricted int64
	err := h.db.QueryRow(r.Context(), `
		SELECT COUNT(*),
		       COUNT(*) FILTER (WHERE outcome = 'allowed'),
		       COUNT(*) FILTER (WHERE outcome = 'restricted')
		  FROM age_gate_events
		 WHERE created_at >= $1`, since).Scan(&total, &allowed, &restricted)
	if err != nil {
		middleware.InternalError(w)
		return
	}

	bucketRows, err := h.db.Query(r.Context(), `
		SELECT age_bucket, outcome, COUNT(*)
		  FROM age_gate_events
		 WHERE created_at >= $1
		 GROUP BY age_bucket, outcome
		 ORDER BY age_bucket, outcome`, since)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer bucketRows.Close()

	byBucket := []ageGateBucketStat{}
	for bucketRows.Next() {
		var row ageGateBucketStat
		if err := bucketRows.Scan(&row.AgeBucket, &row.Outcome, &row.Count); err != nil {
			middleware.InternalError(w)
			return
		}
		byBucket = append(byBucket, row)
	}
	if bucketRows.Err() != nil {
		middleware.InternalError(w)
		return
	}

	sourceRows, err := h.db.Query(r.Context(), `
		SELECT source,
		       COUNT(*) FILTER (WHERE outcome = 'allowed'),
		       COUNT(*) FILTER (WHERE outcome = 'restricted')
		  FROM age_gate_events
		 WHERE created_at >= $1
		 GROUP BY source
		 ORDER BY source`, since)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer sourceRows.Close()

	bySource := []ageGateSourceStat{}
	for sourceRows.Next() {
		var row ageGateSourceStat
		if err := sourceRows.Scan(&row.Source, &row.Allowed, &row.Restricted); err != nil {
			middleware.InternalError(w)
			return
		}
		bySource = append(bySource, row)
	}
	if sourceRows.Err() != nil {
		middleware.InternalError(w)
		return
	}

	dailyRows, err := h.db.Query(r.Context(), `
		SELECT to_char(date_trunc('day', created_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'),
		       COUNT(*) FILTER (WHERE outcome = 'allowed'),
		       COUNT(*) FILTER (WHERE outcome = 'restricted')
		  FROM age_gate_events
		 WHERE created_at >= $1
		 GROUP BY 1
		 ORDER BY 1`, since)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer dailyRows.Close()

	daily := []ageGateDailyStat{}
	for dailyRows.Next() {
		var row ageGateDailyStat
		if err := dailyRows.Scan(&row.Date, &row.Allowed, &row.Restricted); err != nil {
			middleware.InternalError(w)
			return
		}
		daily = append(daily, row)
	}
	if dailyRows.Err() != nil {
		middleware.InternalError(w)
		return
	}

	var ratePct float64
	if total > 0 {
		ratePct = float64(restricted*10000/total) / 100
	}

	middleware.JSON(w, http.StatusOK, map[string]any{
		"window_days":          days,
		"total_checks":         total,
		"allowed_count":        allowed,
		"restricted_count":     restricted,
		"restriction_rate_pct": ratePct,
		"by_age_bucket":        byBucket,
		"by_source":            bySource,
		"daily":                daily,
	})
}
