package attempt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qwish/backend/internal/domain/quiz"
	"github.com/qwish/backend/internal/domain/streak"
)

// Two learners answer the same quiz identically; the one inside an open daily
// window earns exactly double and is told so.
func TestCompleteDoublesPointsInsideDailyWindow(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set — skipping database integration test")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	tag := fmt.Sprintf("boost%d", time.Now().UnixNano())
	newUser := func(role, name string) string {
		var id string
		must(role, pool.QueryRow(ctx, `INSERT INTO users (supabase_uid, full_name, display_name, email, role)
			VALUES (gen_random_uuid(), $1, $1, $1||'@example.test', $2) RETURNING id`, name+tag, role).Scan(&id))
		t.Cleanup(func() {
			pool.Exec(ctx, `DELETE FROM points_ledger WHERE user_id=$1`, id)
			pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
		})
		return id
	}
	teacher := newUser("teacher", "t")
	var quizID string
	must("quiz", pool.QueryRow(ctx, `INSERT INTO quizzes (created_by, title, type, visibility, status, published_at)
		VALUES ($1, $2, 'knowledge_check', 'public', 'published', now()) RETURNING id`, teacher, tag).Scan(&quizID))
	for i := 1; i <= 4; i++ {
		_, err := pool.Exec(ctx, `INSERT INTO questions (quiz_id, position, type, prompt, options, correct_answer, time_limit_seconds)
			VALUES ($1, $2, 'multiple_choice', $3, '["A","B","C","D"]', '"A"', 30)`, quizID, i, fmt.Sprintf("Q%d %s", i, tag))
		must("question", err)
	}
	svc := NewService(pool, quiz.NewService(pool), streak.NewService(pool))
	play := func(student string) *CompleteResp {
		t.Helper()
		st, err := svc.Start(ctx, student, quizID, "")
		must("start", err)
		for _, q := range st.Questions {
			_, err := svc.SubmitAnswer(ctx, student, st.AttemptID, AnswerReq{QuestionID: q.ID, Answer: json.RawMessage(`"A"`)})
			must("answer", err)
		}
		_, err = pool.Exec(ctx, `UPDATE question_responses SET time_taken_ms=8000 WHERE attempt_id=$1`, st.AttemptID)
		must("force time", err)
		res, err := svc.Complete(ctx, student, st.AttemptID)
		must("complete", err)
		return res
	}

	plain := newUser("student", "plain")
	boosted := newUser("student", "boosted")
	_, err = pool.Exec(ctx, `INSERT INTO streaks (user_id, boost_until) VALUES ($1, now() + interval '10 minutes')`, boosted)
	must("open window", err)

	p, b := play(plain), play(boosted)
	if p.PointsDelta <= 0 || p.BoostApplied {
		t.Fatalf("plain: %d points, boost %v", p.PointsDelta, p.BoostApplied)
	}
	if b.PointsDelta != 2*p.PointsDelta || !b.BoostApplied {
		t.Fatalf("boosted: %d points (boost %v), want %d", b.PointsDelta, b.BoostApplied, 2*p.PointsDelta)
	}
	// Reopening the result from history still says the window doubled it.
	for student, want := range map[string]bool{plain: false, boosted: true} {
		res := p
		if want {
			res = b
		}
		got, err := svc.GetResult(ctx, student, res.AttemptID)
		must("result", err)
		if got["boost_applied"] != want {
			t.Fatalf("history boost_applied = %v, want %v", got["boost_applied"], want)
		}
	}
}
