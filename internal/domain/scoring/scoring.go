package scoring

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/cache"
)

// Config holds point economy config values loaded at attempt start.
type Config struct {
	BasePointsPerQuestion  float64         `json:"base_points_per_question"`
	PerformanceBonusPct75  float64         `json:"performance_bonus_pct_75"`
	DeductionPctBelow50    float64         `json:"deduction_pct_below_50"`
	StreakBonus7Day        float64         `json:"streak_bonus_7_day"`
	StreakBonus15Day       float64         `json:"streak_bonus_15_day"`
	StreakBonus30Day       float64         `json:"streak_bonus_30_day"`
	ComboMultiplierStep    float64         `json:"combo_multiplier_step"`
	ClueRevealDeductionPer float64         `json:"clue_reveal_deduction_per_clue"`
	PointsExpiryMonths     float64         `json:"points_expiry_months"`
	StreakRepairCostPerDay float64         `json:"streak_repair_cost_per_day"`
	StreakRepairMinCost    float64         `json:"streak_repair_min_cost"`
	StreakRepairMaxCost    float64         `json:"streak_repair_max_cost"`
	DailyBoostMinutes      float64         `json:"daily_boost_minutes"`
	DailyBoostMultiplier   float64         `json:"daily_boost_multiplier"`
	ConfidenceMultipliers  ConfidenceTable `json:"confidence_multiplier_table"`
}

type ConfidenceTable struct {
	VeryConfidentCorrect float64 `json:"very_confident_correct"`
	PrettySureCorrect    float64 `json:"pretty_sure_correct"`
	NotSureCorrect       float64 `json:"not_sure_correct"`
	VeryConfidentWrong   float64 `json:"very_confident_wrong"`
	PrettySureWrong      float64 `json:"pretty_sure_wrong"`
	NotSureWrong         float64 `json:"not_sure_wrong"`
}

const configTTL = 30 * time.Second

var configs = cache.New[*Config](4)

func InvalidateConfigCache() { configs.Clear() }

// LoadConfig coalesces simultaneous loads; entries are immutable snapshots.
func LoadConfig(ctx context.Context, db *pgxpool.Pool) (*Config, error) {
	return configs.Load(ctx, db.Config().ConnConfig.ConnString(), configTTL, func() (*Config, error) { return loadConfigUncached(ctx, db) })
}

func loadConfigUncached(ctx context.Context, db configQuerier) (*Config, error) {
	rows, err := db.Query(ctx, `SELECT key, value FROM point_economy_config`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	kv := map[string]json.RawMessage{}
	for rows.Next() {
		var k string
		var v json.RawMessage
		rows.Scan(&k, &v)
		kv[k] = v
	}
	return configFromKV(kv), nil
}

// configFromKV builds the config from point_economy_config rows, each missing
// key taking its default. nil gives every default.
func configFromKV(kv map[string]json.RawMessage) *Config {
	cfg := &Config{
		BasePointsPerQuestion:  parseFloat(kv["base_points_per_question"], 10),
		PerformanceBonusPct75:  parseFloat(kv["performance_bonus_pct_75"], 20),
		DeductionPctBelow50:    parseFloat(kv["deduction_pct_below_50"], 50),
		StreakBonus7Day:        parseFloat(kv["streak_bonus_7_day"], 50),
		StreakBonus15Day:       parseFloat(kv["streak_bonus_15_day"], 100),
		StreakBonus30Day:       parseFloat(kv["streak_bonus_30_day"], 250),
		ComboMultiplierStep:    parseFloat(kv["combo_multiplier_step"], 0.5),
		ClueRevealDeductionPer: parseFloat(kv["clue_reveal_deduction_per_clue"], 0.25),
		PointsExpiryMonths:     parseFloat(kv["points_expiry_months"], 6),
		StreakRepairCostPerDay: parseFloat(kv["streak_repair_cost_per_day"], 20),
		StreakRepairMinCost:    parseFloat(kv["streak_repair_min_cost"], 100),
		StreakRepairMaxCost:    parseFloat(kv["streak_repair_max_cost"], 1500),
		DailyBoostMinutes:      parseFloat(kv["daily_boost_minutes"], 30),
		DailyBoostMultiplier:   parseFloat(kv["daily_boost_multiplier"], 2),
	}

	// Confidence table
	ct := ConfidenceTable{
		VeryConfidentCorrect: 1.5,
		PrettySureCorrect:    1.0,
		NotSureCorrect:       0.5,
		VeryConfidentWrong:   -0.5,
		PrettySureWrong:      0,
		NotSureWrong:         0,
	}
	if v, ok := kv["confidence_multiplier_table"]; ok {
		json.Unmarshal(v, &ct)
	}
	cfg.ConfidenceMultipliers = ct
	return cfg
}

func parseFloat(raw json.RawMessage, fallback float64) float64 {
	if raw == nil {
		return fallback
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil {
		return fallback
	}
	return v
}

// QuestionResponse is a minimal struct for scoring.
type QuestionResponse struct {
	QuestionID      string
	QuestionType    string
	CorrectAnswer   json.RawMessage
	StudentAnswer   json.RawMessage
	ConfidenceLevel string
	CluesUsed       int
	ComboLevel      int
}

// ScoreQuestion calculates points for a single question response.
// Returns (isCorrect, pointsEarned).
func ScoreQuestion(resp QuestionResponse, cfg *Config) (bool, int64) {
	isCorrect := checkCorrectness(resp.QuestionType, resp.CorrectAnswer, resp.StudentAnswer)
	base := cfg.BasePointsPerQuestion

	switch resp.QuestionType {
	case "multiple_choice", "eliminate_wrong", "puzzle":
		if isCorrect {
			return true, int64(base)
		}
		return false, 0

	case "confidence_based":
		return scoreConfidence(isCorrect, resp.ConfidenceLevel, base, cfg.ConfidenceMultipliers)

	case "speed_chain":
		if isCorrect {
			multiplier := 1.0 + cfg.ComboMultiplierStep*float64(resp.ComboLevel)
			return true, int64(base * multiplier)
		}
		return false, 0

	case "arrange_order":
		if isCorrect {
			return true, int64(base)
		}
		return false, 0

	case "clue_reveal":
		if isCorrect {
			multiplier := 2.0 - cfg.ClueRevealDeductionPer*float64(resp.CluesUsed)
			if multiplier < 0.5 {
				multiplier = 0.5
			}
			return true, int64(base * multiplier)
		}
		return false, 0
	}
	return false, 0
}

func scoreConfidence(correct bool, level string, base float64, ct ConfidenceTable) (bool, int64) {
	var mult float64
	if correct {
		switch level {
		case "very_confident":
			mult = ct.VeryConfidentCorrect
		case "pretty_sure":
			mult = ct.PrettySureCorrect
		default:
			mult = ct.NotSureCorrect
		}
		return true, int64(base * mult)
	}
	// wrong
	switch level {
	case "very_confident":
		mult = ct.VeryConfidentWrong
	default:
		mult = 0
	}
	pts := int64(base * mult)
	return false, pts // pts can be negative
}

// checkCorrectness compares student answer to correct answer for a question type.
func checkCorrectness(qtype string, correct, student json.RawMessage) bool {
	switch qtype {
	case "multiple_choice", "confidence_based", "eliminate_wrong", "puzzle", "speed_chain", "clue_reveal":
		var c, s string
		json.Unmarshal(correct, &c)
		json.Unmarshal(student, &s)
		return c == s

	case "arrange_order":
		var c, st []string
		json.Unmarshal(correct, &c)
		json.Unmarshal(student, &st)
		return sliceEqual(c, st)
	}
	return false
}

func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ConfigJSON returns the config as JSON for snapshotting.
func (c *Config) JSON() ([]byte, error) {
	return json.Marshal(c)
}

// ConfigFromSnapshot rehydrates a Config from a JSONB snapshot stored on the attempt.
func ConfigFromSnapshot(raw json.RawMessage) (*Config, error) {
	if raw == nil {
		return nil, fmt.Errorf("no config snapshot")
	}
	// Decode over the defaults: a snapshot taken before a key existed (e.g.
	// the daily boost) must not read it as 0.
	cfg := configFromKV(nil)
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// QwishScoreFactors holds the inputs for the Insights diagnostic components.
// The published Qwish Score is the skill rating in rating.go.
type QwishScoreFactors struct {
	TotalCorrect      int
	TotalQuestions    int
	Streak            int
	ActivityCount     int
	SpeedSum          float64
	TotalDifficulty   float64
	CorrectDifficulty float64
}

// QwishScoreComponents are the normalized (0–1) inputs to the learner rating.
// Accuracy uses a 50/50 Beta prior so a small sample cannot produce an
// artificially perfect score. Streak and activity use smooth curves rather
// than milestone jumps.
type QwishScoreComponents struct {
	Accuracy    float64
	Difficulty  float64
	Consistency float64
	Speed       float64
	Activity    float64
}

const (
	accuracyPriorCorrect   = 5.0
	accuracyPriorIncorrect = 5.0
	streakCurveDays        = 14.0
	activityCurveQuizzes   = 20.0
)

// CalculateQwishScoreComponents returns the normalized inputs used by both
// per-attempt scoring and the lifetime Insights rating. Keeping this in the
// scoring package prevents the two endpoints from drifting apart.
func CalculateQwishScoreComponents(f QwishScoreFactors) QwishScoreComponents {
	var c QwishScoreComponents
	if f.TotalQuestions > 0 {
		c.Accuracy = (float64(f.TotalCorrect) + accuracyPriorCorrect) /
			(float64(f.TotalQuestions) + accuracyPriorCorrect + accuracyPriorIncorrect)
	}
	if f.TotalDifficulty > 0 {
		c.Difficulty = f.CorrectDifficulty / f.TotalDifficulty
	}
	if f.TotalCorrect > 0 {
		c.Speed = f.SpeedSum / float64(f.TotalCorrect)
	}
	if f.Streak > 0 {
		c.Consistency = 1 - math.Exp(-float64(f.Streak)/streakCurveDays)
	}
	if f.ActivityCount > 0 {
		c.Activity = 1 - math.Exp(-float64(f.ActivityCount)/activityCurveQuizzes)
	}
	return c
}

// GetQuestionDifficultyCoefficient returns the question-type difficulty prior.
// This is the COLD-START fallback used by scheduler.RecomputeQuestionDifficulty
// when a question has no responses and its quiz carries no subdomain prior.
// Live scoring reads the derived questions.difficulty instead.
func GetQuestionDifficultyCoefficient(qType string) float64 {
	switch qType {
	case "puzzle", "speed_chain":
		return 1.0 // Hard
	case "arrange_order", "confidence_based":
		return 0.8 // Medium-Hard
	case "multiple_choice", "eliminate_wrong":
		return 0.6 // Medium
	case "clue_reveal":
		return 0.4 // Easy
	default:
		return 0.5 // Default
	}
}

// difficultyPointsMultiplier maps a quiz's average derived difficulty to a
// points multiplier, so harder content pays more. 0.60 is the "medium"
// baseline (a medium quiz earns 1.0×); clamped to keep payouts bounded.
func difficultyPointsMultiplier(avgDifficulty float64) float64 {
	if avgDifficulty <= 0 {
		return 1.0
	}
	m := avgDifficulty / 0.60
	if m < 0.8 {
		m = 0.8
	}
	if m > 1.6 {
		m = 1.6
	}
	return m
}

// CalculateFinalScore computes the overall quiz result.
// avgDifficulty is the mean derived difficulty of the answered questions.
// Returns totalPoints after all multipliers.
func CalculateFinalScore(totalCorrect, totalQuestions int, rawPoints int64, scorePct float64,
	cfg *Config, instMultiplier, avgDifficulty float64) int64 {

	var finalPts int64

	// Quiz Difficulty Multiplier
	var difficultyMultiplier float64 = 1.0
	if totalQuestions > 18 {
		difficultyMultiplier = 2.0 // Advanced
	} else if totalQuestions > 12 {
		difficultyMultiplier = 1.5 // Intermediate
	}

	// Performance bonus/deduction on BASE points (separate from per-question combos)
	baseTotal := int64(cfg.BasePointsPerQuestion) * int64(totalCorrect)
	if scorePct >= 75 {
		bonus := int64(float64(baseTotal) * cfg.PerformanceBonusPct75 / 100)
		finalPts = rawPoints + bonus
	} else if scorePct >= 50 {
		finalPts = rawPoints
	} else {
		deduction := int64(float64(baseTotal) * cfg.DeductionPctBelow50 / 100)
		finalPts = rawPoints - deduction
	}

	// Apply quiz-size difficulty, content difficulty, and institution multipliers
	contentMult := difficultyPointsMultiplier(avgDifficulty)
	finalPts = int64(float64(finalPts) * difficultyMultiplier * contentMult * instMultiplier)
	return finalPts
}

type configQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// LoadConfigTx avoids borrowing another connection while the caller holds a transaction.
func LoadConfigTx(ctx context.Context, tx pgx.Tx) (*Config, error) {
	return loadConfigUncached(ctx, tx)
}
