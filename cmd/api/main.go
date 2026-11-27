package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"github.com/qwish/backend/internal/config"
	"github.com/qwish/backend/internal/db"
	"github.com/qwish/backend/internal/domain/activity"
	"github.com/qwish/backend/internal/domain/admin"
	"github.com/qwish/backend/internal/domain/analytics"
	"github.com/qwish/backend/internal/domain/attempt"
	"github.com/qwish/backend/internal/domain/auth"
	"github.com/qwish/backend/internal/domain/avatar"
	"github.com/qwish/backend/internal/domain/college"
	"github.com/qwish/backend/internal/domain/contact"
	"github.com/qwish/backend/internal/domain/cosmetics"
	"github.com/qwish/backend/internal/domain/curriculum"
	"github.com/qwish/backend/internal/domain/demo"
	"github.com/qwish/backend/internal/domain/enrollment"
	"github.com/qwish/backend/internal/domain/featureonboarding"
	"github.com/qwish/backend/internal/domain/institution"
	"github.com/qwish/backend/internal/domain/leaderboard"
	"github.com/qwish/backend/internal/domain/leadership"
	"github.com/qwish/backend/internal/domain/learning"
	"github.com/qwish/backend/internal/domain/metrics"
	"github.com/qwish/backend/internal/domain/notice"
	"github.com/qwish/backend/internal/domain/notification"
	"github.com/qwish/backend/internal/domain/offline"
	"github.com/qwish/backend/internal/domain/onboarding"
	"github.com/qwish/backend/internal/domain/onboardingsession"
	"github.com/qwish/backend/internal/domain/parent"
	"github.com/qwish/backend/internal/domain/points"
	"github.com/qwish/backend/internal/domain/portfolio"
	"github.com/qwish/backend/internal/domain/push"
	"github.com/qwish/backend/internal/domain/quiz"
	"github.com/qwish/backend/internal/domain/recruiter"
	"github.com/qwish/backend/internal/domain/scoring"
	"github.com/qwish/backend/internal/domain/streak"
	"github.com/qwish/backend/internal/domain/studygroup"
	"github.com/qwish/backend/internal/domain/survey"
	"github.com/qwish/backend/internal/domain/teacher"
	"github.com/qwish/backend/internal/domain/upload"
	"github.com/qwish/backend/internal/domain/user"
	"github.com/qwish/backend/internal/domain/useremail"
	"github.com/qwish/backend/internal/jobs"
	mw "github.com/qwish/backend/internal/middleware"
	"github.com/qwish/backend/internal/playintegrity"
	"github.com/qwish/backend/internal/scheduler"
	"github.com/qwish/backend/internal/storage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg := config.Load()

	pool := db.Connect(cfg.DatabaseURL)
	defer pool.Close()

	db.RunMigrations(pool)
	if os.Getenv("MIGRATE_ONLY") == "true" {
		return
	}
	if os.Getenv("BACKFILL_RATINGS") == "true" {
		if n, err := scoring.BackfillRatings(ctx, pool); err != nil {
			log.Fatalf("rating backfill failed: %v", err)
		} else if n > 0 {
			log.Printf("rating backfill: %d learners", n)
		}
		return
	}

	storageCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	s3Client, err := storage.NewS3Client(storageCtx, cfg)
	cancel()
	if err != nil {
		log.Fatalf("S3 configuration: %v", err)
	}
	// Services
	authSvc := auth.NewService(pool, cfg)
	userSvc := user.NewService(pool)
	quizSvc := quiz.NewService(pool)
	streakSvc := streak.NewService(pool)
	demoSvc := demo.NewService(pool, quizSvc)
	obSessionSvc := onboardingsession.NewService(pool, quizSvc)
	attemptSvc := attempt.NewService(pool, quizSvc, streakSvc)
	pushSvc := push.NewService(pool, cfg.FCMProjectID, cfg.FCMCredentialsJSON)
	notifSvc := notification.NewService(pool, cfg.ResendAPIKey, cfg.InstituteURL, cfg.SuperAdminURL)
	notifSvc.SetPusher(func(ctx context.Context, userID, title, body string, data map[string]string) error {
		return pushSvc.DeliverToUser(ctx, userID, push.Payload{Title: title, Body: body, Data: data})
	})
	attemptSvc.SetNotifier(notifSvc)
	obSessionSvc.SetAttempts(attemptSvc)
	offlineSvc := offline.NewService(pool)
	studyGroupSvc := studygroup.NewService(pool)
	workerPool := db.ConnectWorker(cfg.DatabaseURL)
	defer workerPool.Close()
	workerNotif := notification.NewService(workerPool, cfg.ResendAPIKey, cfg.InstituteURL, cfg.SuperAdminURL)
	workerPush := push.NewService(workerPool, cfg.FCMProjectID, cfg.FCMCredentialsJSON)
	workerNotif.SetPusher(func(ctx context.Context, userID, title, body string, data map[string]string) error {
		return workerPush.DeliverToUser(ctx, userID, push.Payload{Title: title, Body: body, Data: data})
	})
	sched := scheduler.New(workerPool, streak.NewService(workerPool), workerPush, workerNotif, user.NewService(workerPool))

	// Handlers
	authH := auth.NewHandler(authSvc)
	authH.SetWelcomeSender(notifSvc)
	avatarH := avatar.NewHandler()
	userH := user.NewHandler(userSvc)
	quizH := quiz.NewHandler(quizSvc)
	demoH := demo.NewHandler(demoSvc)
	obSessionH := onboardingsession.NewHandler(obSessionSvc)
	authH.SetOnboardingClaimer(obSessionSvc)
	integrityVerifier, err := playintegrity.New(cfg.PlayIntegrityMode, cfg.PlayIntegrityCredentials)
	if err != nil {
		log.Fatalf("Play Integrity configuration: %v", err)
	}
	attemptH := attempt.NewHandler(attemptSvc)
	attemptH.SetIntegrityVerifier(integrityVerifier)
	pointsH := points.NewHandler(pool)
	cosmeticsH := cosmetics.NewHandler(cosmetics.NewService(pool))
	streakH := streak.NewHandler(streakSvc)
	leaderboardH := leaderboard.NewHandler(pool)
	userSvc.SetStandings(leaderboardH)
	parentH := parent.NewHandler(pool)
	consentGate := parent.RequireConsent(pool)
	uploadH := upload.NewHandler(s3Client)
	enrollmentSvc := enrollment.NewService(pool)
	enrollmentSvc.SetMailer(func(ctx context.Context, to, subject, body string) error {
		return notifSvc.SendEmail(ctx, to, subject, body, "student_invite")
	})
	institutionH := institution.NewHandler(pool, notifSvc, enrollmentSvc, cfg.AppURL, cfg.TeacherURL)
	teacherH := teacher.NewHandler(pool)
	teacherH.SetClassEndedNotifier(func(ctx context.Context, classID string) {
		institution.NotifyClassEnded(ctx, pool, notifSvc, classID)
	})
	curriculumH := curriculum.NewHandler(curriculum.NewService(pool))
	learningH := learning.NewHandler(pool, notifSvc)
	featureOnboardingH := featureonboarding.NewHandler(pool)
	adminH := admin.NewHandler(pool, cfg, notifSvc)
	metricsH := metrics.NewHandler(pool, admin.MetricsScopeResolver(pool))
	instMetricsH := metrics.NewHandler(pool, institution.MetricsScopeResolver())
	teacherMetricsH := metrics.NewHandler(pool, teacher.MetricsScopeResolver(pool))
	layoutsH := admin.NewLayoutsHandler(pool, "admin_dashboard_layouts", "admin_id", mw.GetAdminID)
	userLayoutsH := admin.NewLayoutsHandler(pool, "user_dashboard_layouts", "user_id", mw.GetUserID)
	onboardingH := onboarding.NewHandler(pool, cfg.TurnstileSecret)
	contactH := contact.NewHandler(pool, notifSvc, cfg.BrandURL, cfg.TurnstileSecret)
	notifH := notification.NewHandler(notifSvc)
	pushH := push.NewHandler(pool)
	offlineH := offline.NewHandler(offlineSvc)
	studyGroupH := studygroup.NewHandler(studyGroupSvc)
	surveyH := survey.NewHandler(pool)
	activityH := activity.NewHandler(pool, notifSvc)
	leadershipH := leadership.NewHandler(pool)
	collegeH := college.NewHandler(pool)
	noticeH := notice.NewHandler(notice.NewService(pool, func(ctx context.Context, userID, title, body, ref string) {
		notifSvc.Emit(ctx, userID, "notice", title, body,
			notification.WithIcon("campaign"), notification.WithColor("indigo"), notification.WithReference(ref))
	}))
	portfolioH := portfolio.NewHandler(pool, notifSvc)

	enrollmentStudentH := enrollment.NewStudentHandler(enrollmentSvc)
	enrollmentInstH := enrollment.NewInstitutionHandler(enrollmentSvc, pool)
	enrollmentTeacherH := enrollment.NewTeacherHandler(enrollmentSvc)
	domainH := enrollment.NewDomainHandler(enrollmentSvc)
	userEmailH := useremail.NewHandler(useremail.NewService(pool, func(ctx context.Context, to, code string) error {
		return notifSvc.SendLoginOTP(ctx, to, code, 10)
	}))
	questionGenerator := &teacher.Generator{APIKey: cfg.AnthropicAPIKey, Model: cfg.AnthropicModel}
	studentAdminH := admin.NewStudentAdminHandler(pool)
	analyticsH := analytics.NewHandler(pool)
	profileEntryH := user.NewProfileEntryHandler(pool)
	recruiterH := recruiter.NewHandler(pool)

	_ = notifSvc
	_ = scoring.LoadConfig // referenced by services

	// Background traffic has its own connection budget.
	queue := jobs.New(workerPool)
	attemptSvc.RegisterJobs(queue)
	scoring.RegisterJobs(queue)
	workerNotif.RegisterJobs(queue)
	quiz.RegisterJobs(queue)
	sched.RegisterJobs(queue)
	teacher.NewHandler(workerPool).RegisterGenerationJobs(queue, questionGenerator)
	responseCache := mw.NewResponseCache()
	// A single replica can keep GCRA state in memory and skip a DB write per
	// limited request; limits then reset on restart.
	if os.Getenv("RATE_LIMIT_STORE") != "memory" {
		mw.ConfigureDistributedRateLimits(pool)
	}
	// A session connection carries invalidations and SSE across replicas.
	go db.Listen(ctx, workerPool, "qwish_cache", func() {
		responseCache.Clear()
		leaderboardH.ClearCache()
		scoring.InvalidateConfigCache()
		userSvc.ClearRecommendationCache()
	}, func(_ context.Context, table string) {
		responseCache.Invalidate(table)
		switch table {
		// Scores and display metadata expire through the leaderboard TTL.
		// Clearing on every answer/user update would defeat shared snapshots.
		case "institutions", "enrollments", "group_students":
			leaderboardH.ClearCache()
		}
		// Recommendations follow the same rule as cached responses: learner
		// activity expires through their 15s TTL; content changes clear them.
		if !mw.IsActivityTable(table) {
			userSvc.ClearRecommendationCache()
		}
		if table == "point_economy_config" {
			scoring.InvalidateConfigCache()
		}
	})
	go notifSvc.StartBroadcast(ctx, workerPool)
	// Each worker holds a worker-pool connection while it runs a job, beside the
	// two LISTEN connections and one spare for the scheduler and maintenance.
	if need := int32(cfg.JobWorkers) + 3; workerPool.Config().MaxConns < need {
		log.Fatalf("JOB_WORKERS=%d needs WORKER_DB_MAX_CONNS of at least %d", cfg.JobWorkers, need)
	}
	queue.Start(ctx, cfg.JobWorkers)
	defer queue.Wait()
	// Router
	r := chi.NewRouter()
	r.Use(responseCache.ClearOnWrite)
	r.Use(mw.ObserveRequests)
	r.Use(mw.RequestLog)
	r.Use(chimw.Recoverer)
	r.Use(mw.RequestID)
	r.Use(mw.LimitBody)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
			if cfg.AppEnv == "production" {
				w.Header().Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, req)
		})
	})
	allowedOrigins := buildOriginSet(cfg.AllowedOrigins)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			origin := req.Header.Get("Origin")
			if allowedOrigins == nil {
				// wildcard: allow all
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if origin != "" && allowedOrigins[origin] {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Qwish-Client, Idempotency-Key, Prefer, Last-Event-ID")
			// Browsers hide response headers from scripts unless listed here.
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id, Retry-After, X-RateLimit-Remaining, X-Import-Skipped, Content-Disposition, Location")
			if req.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, req)
		})
	})

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		mw.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	var draining atomic.Bool
	r.Get("/ready", readinessHandler(pool.Ping, &draining))

	// ==========================================
	// API v1
	// ==========================================
	r.Route("/api/v1", func(r chi.Router) {
		if cfg.AppEnv != "production" && cfg.RecruiterTestLoginSecret != "" {
			r.With(mw.RateLimit(20, time.Hour)).Post("/auth/recruiter-test-login", authH.RecruiterTestLogin)
		}

		// Stream route must bypass the 30s timeout middleware
		r.Group(func(r chi.Router) {
			r.Use(mw.Authenticate(cfg.SupabaseJWTSecret, cfg.SupabaseURL, pool))
			r.Get("/users/me/notifications/stream", notifH.Stream)
		})

		// ---- Internal profiling (query plans and goroutine leaks) ----
		// Authenticated by CRON_SECRET only, so it sits outside the Supabase
		// auth group — an ops/cron caller has no JWT. Runs in production too,
		// since that is where the data lives, and is registered ONLY when
		// CRON_SECRET is non-empty: RequireCronSecret compares a missing
		// header against the configured value, so an empty secret would leave
		// the endpoint unauthenticated.
		// Outside the 30s timeout group as well — EXPLAIN ANALYZE executes
		// every query and the handler enforces its own 60s budget. The runtime
		// leak profile is a point-in-time snapshot.
		if cfg.CronSecret != "" {
			r.Route("/internal/profile", func(r chi.Router) {
				r.Use(mw.RequireCronSecret(cfg.CronSecret))
				r.Get("/quiz-list", quizH.Profile)
				r.Get("/goroutine-leak", pprof.Handler("goroutineleak").ServeHTTP)
				r.Get("/goroutine", pprof.Handler("goroutine").ServeHTTP)
				r.With(mw.WriteDeadline(2*time.Minute)).Get("/cpu", pprof.Profile)
				r.Get("/operational-metrics", mw.OperationalMetrics(pool, workerPool, responseCache))
			})
		}

		// ---- Internal cron endpoints ----
		// Triggered by the Lightsail systemd timers in deploy/cron (or Render
		// cron services during transition). Scheduling lives outside the process.
		// Authenticated by
		// CRON_SECRET only — a cron caller has no Supabase JWT — and registered
		// ONLY when the secret is non-empty, since RequireCronSecret compares a
		// missing header against the configured value and an empty secret would
		// leave these open. Outside the 30s timeout group: nightly sweeps over
		// the whole ledger take longer than a request.
		if cfg.CronSecret != "" {
			r.Route("/internal/cron", func(r chi.Router) {
				r.Use(mw.RequireCronSecret(cfg.CronSecret))
				r.Use(mw.WriteDeadline(15 * time.Minute))
				r.Use(chimw.Timeout(15 * time.Minute))
				r.Post("/expire-points", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.ExpirePoints(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/reset-streaks", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.ResetStreaks(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/snapshot-leaderboard", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SnapshotLeaderboard(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/close-expired-quizzes", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.CloseExpiredQuizzes(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/abandon-stale-attempts", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.AbandonStaleAttempts(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/assignment-reminders", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendAssignmentReminders(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/purge-onboarding-sessions", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.PurgeOnboardingSessions(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/purge-attempt-behavior", func(w http.ResponseWriter, r *http.Request) {
					deleted, err := attemptSvc.PurgeExpiredBehavior(r.Context())
					if err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]int64{"deleted": deleted})
				})
				r.Post("/streak-nudges", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendStreakNudges(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/weekly-digests", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendWeeklyDigests(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/rank-change-alerts", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendRankChangeAlerts(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/weekly-insights-email", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendWeeklyInsightsEmail(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/avatar-personas", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.RefreshAvatarPersonas(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/recompute-question-difficulty", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.RecomputeQuestionDifficulty(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/teacher-notifications", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.SendTeacherNotifications(r.Context(), cfg.TeacherURL); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/dispatch-announcements", func(w http.ResponseWriter, r *http.Request) {
					if err := sched.DispatchAnnouncements(r.Context()); err != nil {
						mw.InternalError(w)
						return
					}
					mw.JSON(w, http.StatusOK, map[string]string{"message": "done"})
				})
				r.Post("/end-inactive-enrollments", func(w http.ResponseWriter, r *http.Request) {
					warn, ended, err := enrollmentSvc.EndInactive(r.Context(), time.Now())
					if err != nil {
						mw.InternalError(w)
						return
					}
					for _, n := range warn {
						notifSvc.Emit(r.Context(), n.UserID, "system", "Join a class to stay at "+n.InstitutionName,
							"Your enrollment ends on "+n.EndsOn.Format("2 Jan")+" unless you join a class.",
							notification.WithIcon("school"), notification.WithReference("autoend-warn:"+n.UserID+":"+n.InstitutionName))
					}
					for _, n := range ended {
						notifSvc.Emit(r.Context(), n.UserID, "system", "You left "+n.InstitutionName,
							"You had no class there for 90 days. Your history is still in Past classes.",
							notification.WithIcon("school"), notification.WithReference("autoend:"+n.UserID+":"+n.InstitutionName))
					}
					mw.JSON(w, http.StatusOK, map[string]int{"warned": len(warn), "ended": len(ended)})
				})
			})
		}

		// Generation preserves the existing synchronous contract; callers can opt
		// into durable 202 jobs using Prefer: respond-async or ?async=true.
		r.Group(func(r chi.Router) {
			r.Use(mw.Authenticate(cfg.SupabaseJWTSecret, cfg.SupabaseURL, pool))
			r.Use(mw.RequireUserRecord(), mw.RequireRole("teacher"), mw.RateLimitByUser(20, time.Hour))
			r.Use(mw.WriteDeadline(100*time.Second), chimw.Timeout(95*time.Second))
			r.Post("/teacher/questions/generate", teacherH.GenerateQuestions(questionGenerator))
		})
		// Normal endpoints subject to 30s timeout
		r.Group(func(r chi.Router) {
			r.Use(chimw.Timeout(30 * time.Second))

			// ------ Public Institution Onboarding ------
			r.Route("/onboarding", func(r chi.Router) {
				// Public + unauthenticated registration — rate-limit per IP.
				r.With(mw.RateLimit(5, 10*time.Minute)).Post("/institution", onboardingH.RegisterInstitution)
				r.Get("/institution/status", onboardingH.CheckStatus)
				r.Get("/taxonomy", responseCache.Wrap(300*time.Second, obSessionH.Taxonomy))

				// Pre-signup calibration. The opaque session bearer credential is
				// carried in Authorization, never in a loggable URL path.
				r.Route("/session", func(r chi.Router) {
					r.With(mw.RateLimit(10, 10*time.Minute)).Post("/", obSessionH.Create)
					r.Patch("/", obSessionH.UpdatePrefs)
					r.Get("/recommendations", obSessionH.Recommendations)
					r.Get("/quizzes/{quizId}", obSessionH.Questions)
					r.With(mw.RateLimit(30, 10*time.Minute)).Post("/submit", obSessionH.Submit)
					r.Get("/sampler", obSessionH.Sampler)
					r.With(mw.RateLimit(30, 10*time.Minute)).Post("/sampler/submit", obSessionH.SubmitSampler)
				})
			})

			// ------ Public Avatars (deterministic SVG, no auth) ------
			r.Get("/avatars/options", responseCache.Wrap(300*time.Second, avatarH.Meta))
			r.Get("/avatars/{seed}", avatarH.Get)

			// ------ Public Contact Form ------
			// Public + unauthenticated, so rate-limit per IP to curb spam/abuse.
			r.With(mw.RateLimit(5, 10*time.Minute)).Post("/contact", contactH.Submit)
			r.Get("/surveys/{slug}", surveyH.PublicGet)
			// R14 — read-only parent summary; the token is the capability.
			r.With(mw.RateLimit(60, time.Minute)).Get("/public/parent-summaries/{token}", teacherH.PublicParentSummary)
			r.With(mw.RateLimit(120, time.Minute)).Post("/surveys/{slug}/responses", surveyH.Submit)

			// ------ Public Demo Quizzes (onboarding, no auth) ------
			// Curated demo quizzes played before login; graded statelessly.
			r.Route("/demo", func(r chi.Router) {
				r.Get("/quizzes", demoH.List)
				r.Get("/quizzes/{quizId}", demoH.Questions)
				r.With(mw.RateLimit(30, 10*time.Minute)).Post("/quizzes/{quizId}/score", demoH.Score)
				// Called by the website/app after a visitor who played a demo signs up.
				r.With(mw.RateLimit(10, 10*time.Minute)).Post("/quizzes/{quizId}/registered", demoH.Registered)
			})

			// ------ AUTH (public) ------
			r.Route("/auth", func(r chi.Router) {
				r.With(mw.RateLimit(30, 10*time.Minute)).Post("/age-gate", authH.VerifyAgeGate)
				// Sends an email per call — limit per-IP (burst/abuse) and per-email
				// (targeted spam to one inbox) to curb OTP spam.
				r.With(
					mw.RateLimit(5, 15*time.Minute),
					mw.RateLimitByJSONField(3, 15*time.Minute, "email"),
				).Post("/send-otp", authH.SendOTP)
				r.With(
					mw.RateLimit(10, 15*time.Minute),
					mw.RateLimitByJSONField(5, 15*time.Minute, "email"),
				).Post("/verify-otp", authH.VerifyOTP)
				r.Post("/refresh", authH.Refresh)
				r.Get("/teacher-invite", authH.GetTeacherInvite)

				// Passkey (WebAuthn) login — alternative to OTP. Public; the
				// begin step is rate-limited per IP and per email to curb abuse.
				r.With(
					mw.RateLimit(10, 15*time.Minute),
					mw.RateLimitByJSONField(5, 15*time.Minute, "email"),
				).Post("/passkey/login/begin", authH.PasskeyLoginBegin)
				r.Post("/passkey/login/finish", authH.PasskeyLoginFinish)

				// Usernameless (conditional-UI / autofill) login — no email.
				r.With(
					mw.RateLimit(10, 15*time.Minute),
				).Post("/passkey/login/begin-discoverable", authH.PasskeyLoginBeginDiscoverable)
				r.Post("/passkey/login/finish-discoverable", authH.PasskeyLoginFinishDiscoverable)

				// User (teacher) passkey login — same shapes as the admin routes
				// above, but resolved against the users table. Public.
				r.With(
					mw.RateLimit(10, 15*time.Minute),
					mw.RateLimitByJSONField(5, 15*time.Minute, "email"),
				).Post("/passkey/user/login/begin", authH.UserPasskeyLoginBegin)
				r.Post("/passkey/user/login/finish", authH.UserPasskeyLoginFinish)
				r.With(
					mw.RateLimit(10, 15*time.Minute),
				).Post("/passkey/user/login/begin-discoverable", authH.UserPasskeyLoginBeginDiscoverable)
				r.Post("/passkey/user/login/finish-discoverable", authH.UserPasskeyLoginFinishDiscoverable)

				// JWT-only (user may not exist in DB yet)
				r.Group(func(r chi.Router) {
					r.Use(mw.AuthenticateJWTOnly(cfg.SupabaseJWTSecret, cfg.SupabaseURL))
					r.Post("/create-profile", authH.CreateProfile)
				})

				// Protected auth routes
				r.Group(func(r chi.Router) {
					r.Use(mw.Authenticate(cfg.SupabaseJWTSecret, cfg.SupabaseURL, pool))
					r.Post("/logout", authH.Logout)
					// Ends every session on every device. Distinct from /logout,
					// which only forwards to Supabase and is a no-op for a
					// passkey session.
					r.Post("/sessions/revoke-all", authH.RevokeAllSessions)
					r.Patch("/referral-code", authH.UpdateReferralCode)

					// Passkey enrolment & management for the signed-in admin.
					r.Post("/passkey/register/begin", authH.PasskeyRegisterBegin)
					r.Post("/passkey/register/finish", authH.PasskeyRegisterFinish)
					r.Get("/passkey/credentials", authH.PasskeyList)
					r.Patch("/passkey/credentials/{id}", authH.PasskeyRename)
					r.Post("/passkey/credentials/{id}/primary", authH.PasskeySetPrimary)
					r.Delete("/passkey/credentials/{id}", authH.PasskeyDelete)

					// User (teacher) passkey enrolment & management for the
					// signed-in user (users table).
					r.Post("/passkey/user/register/begin", authH.UserPasskeyRegisterBegin)
					r.Post("/passkey/user/register/finish", authH.UserPasskeyRegisterFinish)
					r.Get("/passkey/user/credentials", authH.UserPasskeyList)
					r.Patch("/passkey/user/credentials/{id}", authH.UserPasskeyRename)
					r.Post("/passkey/user/credentials/{id}/primary", authH.UserPasskeySetPrimary)
					r.Delete("/passkey/user/credentials/{id}", authH.UserPasskeyDelete)
				})
			})

			// ------ Protected routes (all require auth) ------
			r.Group(func(r chi.Router) {
				r.Use(mw.Authenticate(cfg.SupabaseJWTSecret, cfg.SupabaseURL, pool))

				// Recruiter tenancy is enforced again inside every handler. The
				// organisation is derived from membership, never from request input.
				r.Route("/recruiter", func(r chi.Router) {
					r.Use(mw.RateLimitByUser(240, time.Minute))
					r.Get("/context", recruiterH.Context)
					r.Get("/overview", recruiterH.Overview)
					r.Get("/candidates", recruiterH.Candidates)
					r.Get("/candidates/{candidateId}", recruiterH.Candidate)
					r.Put("/candidates/{candidateId}/shortlist", recruiterH.Shortlist)
					r.Delete("/candidates/{candidateId}/shortlist", recruiterH.RemoveShortlist)
				})

				// Users (self)
				r.With(mw.RequireUserRecord()).Get("/users/me", userH.GetMe)
				r.Patch("/users/me", userH.UpdateMe)
				r.Delete("/users/me", userH.DeleteMe)
				r.Get("/users/me/stats", responseCache.Wrap(10*time.Second, userH.GetMyStats))
				r.With(mw.RateLimitByUser(30, time.Minute)).Get("/users/me/story-stats", userH.GetMyStoryStats)
				r.Get("/users/me/sign-ins", authH.MySignIns)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(30, time.Minute)).Get("/users/me/badges", userH.GetMyBadges)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(6, time.Hour)).Post("/users/me/scorecard-shares", userH.RecordMyScorecardShare)
				r.Get("/users/me/attempts", userH.GetMyAttempts)
				r.With(mw.RequireUserRecord()).Get("/users/me/avatar", userH.GetMyAvatar)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(30, time.Minute)).Put("/users/me/avatar", userH.WearMyAvatar)
				r.With(mw.RequireUserRecord()).Get("/users/me/cosmetics", cosmeticsH.Get)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(20, time.Minute)).Post("/users/me/cosmetics/{id}/purchase", cosmeticsH.Purchase)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(30, time.Minute)).Put("/users/me/cosmetics/equipped", cosmeticsH.Equip)
				r.Get("/users/me/points", pointsH.GetBalance)
				r.Get("/users/me/points/ledger", pointsH.GetLedger)
				r.With(mw.RequireUserRecord()).Get("/users/me/streak", streakH.GetStreak)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(10, time.Minute)).Post("/users/me/streak/repair", streakH.Repair)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(120, time.Minute)).Get("/users/me/rank", userH.GetMyRank)
				r.Get("/users/me/profile-views", userH.GetMyProfileViews)
				r.Get("/users/me/milestones", responseCache.Wrap(10*time.Second, userH.GetMyMilestones))
				r.Get("/users/me/education", responseCache.Wrap(30*time.Second, userH.GetMyEducation))
				r.Post("/users/me/education", userH.AddMyEducation)
				r.Delete("/users/me/education/{id}", userH.DeleteMyEducation)
				r.Get("/users/me/notifications", notifH.List)
				r.Get("/users/me/notifications/unread-count", notifH.UnreadCount)
				r.Patch("/users/me/notifications/read-all", notifH.MarkAllRead)
				r.Patch("/users/me/notifications/{id}/read", notifH.MarkRead)
				r.With(mw.RequireUserRecord()).Post("/users/me/devices", pushH.Register)
				r.With(mw.RequireUserRecord()).Delete("/users/me/devices/{token}", pushH.Unregister)
				r.Get("/users/me/skills", responseCache.Wrap(30*time.Second, userH.GetMySkills))
				r.Post("/users/me/skills", userH.AddMySkill)
				r.Delete("/users/me/skills/{skill}", userH.DeleteMySkill)

				// The rest of the CV. Education and skills have their own
				// tables already; experience, certifications, achievements and
				// courses share one shape, so they share one endpoint.
				r.Get("/users/me/profile-entries", profileEntryH.List)
				r.Post("/users/me/profile-entries", profileEntryH.Create)
				r.Patch("/users/me/profile-entries/{entryId}", profileEntryH.Update)
				r.Delete("/users/me/profile-entries/{entryId}", profileEntryH.Delete)
				r.Post("/users/me/profile-entries/{entryId}/submit", profileEntryH.Submit)
				r.Get("/users/me/profile-entries/{entryId}/reviews", profileEntryH.Reviews)
				r.Put("/users/me/profile-entries/{entryId}/pin", profileEntryH.Pin)
				r.Patch("/users/me/domain", userH.UpdateMyDomain)
				r.Get("/users/me/recommendations", userH.GetMyRecommendations)
				r.With(mw.RequireUserRecord()).Get("/users/me/content", userH.GetMyAppContent)
				r.With(mw.RequireUserRecord(), mw.RateLimitByUser(240, time.Minute)).Post("/users/me/content/{kind}/{contentId}/events", userH.RecordMyContentEvent)
				r.With(mw.RequireUserRecord()).Get("/users/me/quiz-pick", userH.PickMyQuiz)
				r.Get("/users/me/learning-preferences", responseCache.Wrap(30*time.Second, userH.GetMyLearningPreferences))
				r.Patch("/users/me/learning-preferences", userH.UpdateMyLearningPreferences)
				r.Get("/users/me/report-card", userH.GetMyReportCardPDF)
				r.Get("/users/{userId}/profile", userH.GetPublicProfile)

				// Settings: dark mode (theme) + privacy (private-by-default / recruiter visibility)
				r.Get("/users/me/settings", userH.GetMySettings)
				r.Patch("/users/me/settings", userH.UpdateMySettings)

				// Notification preferences (push alerts opt-in/out)
				r.Get("/users/me/notification-preferences", userH.GetMyNotifPrefs)
				r.Patch("/users/me/notification-preferences", userH.UpdateMyNotifPrefs)

				// Weekly score insights
				r.Get("/users/me/insights/weekly", responseCache.Wrap(30*time.Second, userH.GetMyWeeklyInsights))
				r.With(mw.RequireUserRecord()).Get("/users/me/insights/breakdown", responseCache.Wrap(30*time.Second, userH.GetMyInsightsBreakdown))
				r.Get("/users/me/insights/trend", responseCache.Wrap(30*time.Second, userH.GetMyScoreTrend))
				r.With(mw.RequireUserRecord()).Get("/users/me/insights/performance", responseCache.Wrap(30*time.Second, userH.GetMyPerformance))
				r.Get("/users/me/notices", noticeH.Mine)
				r.Get("/users/me/learning-summary", responseCache.Wrap(15*time.Second, learningH.StudentSummary))
				r.Get("/users/me/assignments", learningH.StudentAssignments)
				r.With(mw.RequireRole("student")).Get("/users/me/curricula", learningH.StudentCurricula)

				// Teacher forms and polls — student side.
				r.Group(func(r chi.Router) {
					r.Use(mw.RequireRole("student"))
					activityH.StudentRoutes(r)
				})

				// Offline mode: prefetch practice pack + sync offline results
				r.Get("/offline/pack", offlineH.GetPack)
				r.Post("/offline/sync", offlineH.Sync)

				// Enrollment: join institute first (code or invite + domain OTP when configured),
				// then join classes inside that institute.
				r.With(mw.RequireRole("student")).Post("/students/join/institute/preview", enrollmentStudentH.PreviewJoinInstitute)
				r.With(mw.RequireRole("student")).Post("/students/join/institute/confirm", enrollmentStudentH.ConfirmJoinInstitute)
				r.With(mw.RequireRole("student")).Post("/students/join/preview", enrollmentStudentH.PreviewJoin)
				r.With(mw.RequireRole("student")).Post("/students/join/confirm", enrollmentStudentH.ConfirmJoin)
				r.With(mw.RequireRole("student")).Post("/students/join-class", enrollmentStudentH.JoinClass)
				r.With(mw.RequireRole("student")).Get("/students/invites", enrollmentStudentH.MyInvites)
				r.With(mw.RequireRole("student")).Post("/students/invites/{inviteId}/accept", enrollmentStudentH.AcceptInvite)
				r.Get("/users/me/enrollment", enrollmentStudentH.Mine)
				r.With(mw.RequireRole("student")).Get("/users/me/enrollments", enrollmentStudentH.ListMine)
				r.With(mw.RequireRole("student")).Get("/users/me/past-classes", enrollmentStudentH.PastClasses)
				r.With(mw.RequireRole("student")).Get("/users/me/past-classes/{groupId}/concepts", enrollmentStudentH.PastClassConcepts)
				r.With(mw.RequireRole("student")).Put("/users/me/active-institution", enrollmentStudentH.SetActive)
				r.With(mw.RequireRole("student")).Post("/users/me/enrollments/{enrollmentId}/leave", enrollmentStudentH.Leave)
				r.Get("/users/me/emails", userEmailH.List)
				r.With(mw.RateLimitByUser(10, time.Hour)).Post("/users/me/emails", userEmailH.Add)
				r.With(mw.RateLimitByUser(30, time.Hour)).Post("/users/me/emails/{emailId}/verify", userEmailH.Verify)
				r.With(mw.RateLimitByUser(10, time.Hour)).Post("/users/me/emails/{emailId}/resend", userEmailH.Resend)
				r.Delete("/users/me/emails/{emailId}", userEmailH.Remove)

				// Social: batchmate follows
				r.With(consentGate).Post("/users/{userId}/follow", studyGroupH.Follow)
				r.Delete("/users/{userId}/follow", studyGroupH.Unfollow)
				r.Get("/users/me/following", studyGroupH.Following)
				r.Get("/users/me/followers", studyGroupH.Followers)

				// Study groups (private leagues)
				r.With(consentGate).Post("/study-groups", studyGroupH.Create)
				r.Get("/study-groups", studyGroupH.ListMine)
				r.With(consentGate).Post("/study-groups/join", studyGroupH.Join)
				r.Get("/study-groups/{groupId}", studyGroupH.Get)
				r.Delete("/study-groups/{groupId}", studyGroupH.Archive)
				r.Post("/study-groups/{groupId}/leave", studyGroupH.Leave)
				r.Get("/study-groups/{groupId}/leaderboard", studyGroupH.Leaderboard)

				// Quiz browser (student / teacher)
				// Must precede /quizzes/{quizId}, otherwise chi treats "featured"
				// as a quiz id.
				r.Get("/quizzes/featured", responseCache.Wrap(30*time.Second, userH.GetFeaturedQuizzes))
				r.Get("/quizzes", responseCache.Wrap(10*time.Second, quizH.List))
				r.Get("/quizzes/{quizId}", quizH.Get)
				r.With(mw.RateLimitByUser(60, time.Minute)).Get("/quizzes/{quizId}/leaderboard", quizH.Leaderboard)
				r.With(mw.RequireUserRecord(), mw.RequireRole("student")).Get("/quizzes/{quizId}/rating", quizH.GetRating)
				r.With(mw.RequireUserRecord(), mw.RequireRole("student"), mw.RateLimitByUser(60, time.Minute)).Put("/quizzes/{quizId}/rating", quizH.PutRating)
				r.Post("/quizzes/{quizId}/save", quizH.Save)
				r.Delete("/quizzes/{quizId}/save", quizH.Unsave)
				r.Get("/quizzes/{quizId}/share", quizH.Share)
				r.Post("/quizzes/{quizId}/reports", quizH.ReportQuiz)
				r.Post("/quizzes/{quizId}/questions/{questionId}/reports", quizH.ReportQuestion)

				// Attempts. Rate limited per user: these routes mint points, so a
				// script hammering them is the cheapest attack surface here.
				r.Group(func(r chi.Router) {
					r.Use(mw.RequireUserRecord())
					r.Use(mw.RateLimitByUser(300, time.Minute))
					r.Post("/quizzes/{quizId}/attempts", attemptH.Start)
					r.Post("/attempts/{attemptId}/answers", attemptH.SubmitAnswer)
					r.With(mw.RateLimit(300, time.Minute)).Post("/attempts/{attemptId}/behavior", attemptH.RecordBehavior)
					r.Post("/attempts/{attemptId}/questions/{questionId}/clue", attemptH.RevealClue)
					r.Post("/attempts/{attemptId}/complete", attemptH.Complete)
				})
				r.Get("/attempts/{attemptId}", attemptH.GetResult)
				r.Get("/attempts/{attemptId}/progress", attemptH.GetProgress)
				r.Get("/attempts/{attemptId}/session", attemptH.Resume)

				// Leaderboard
				r.With(mw.RateLimitByUser(120, time.Minute)).Get("/leaderboard", leaderboardH.Get)

				// Parent
				r.Post("/parent/link-invite", parentH.GenerateInvite)
				r.With(mw.RateLimitByUser(10, time.Hour)).Post("/parent/link", parentH.Link)
				r.Post("/parent/link/{linkId}/accept", parentH.Accept)
				r.Delete("/parent/link/{linkId}", parentH.Revoke)
				r.Get("/parent/children", parentH.ListChildren)
				r.Get("/parent/children/{studentId}/overview", parentH.ChildOverview)

				// ---- Teacher routes ----
				r.Route("/teacher", func(r chi.Router) {
					r.Use(mw.RequireRole("teacher"))
					curriculumH.TeacherRoutes(r)
					r.Post("/remedial-groups", teacherH.CreateRemedialGroup)
					r.Get("/remedial-groups/{groupId}/progress", teacherH.RemedialProgress)
					r.Get("/notices/audiences", noticeH.Audiences)
					r.With(mw.RateLimitByUser(30, time.Hour)).Post("/notices", noticeH.Send)
					r.Get("/notices", noticeH.List)
					r.Get("/overview", responseCache.Wrap(15*time.Second, teacherH.Overview))
					r.Get("/attention", responseCache.Wrap(10*time.Second, teacherH.Attention))
					r.Get("/feature-onboarding", featureOnboardingH.List)
					r.Put("/feature-onboarding/{featureKey}", featureOnboardingH.Update)
					r.Get("/quizzes/taxonomy", responseCache.Wrap(300*time.Second, quizH.GetTaxonomy))
					r.Get("/quizzes/favorites", quizH.TeacherListFavorites)
					r.Get("/quizzes", responseCache.Wrap(10*time.Second, quizH.TeacherList))
					r.Post("/quizzes", quizH.TeacherCreate)
					r.Put("/quizzes/{quizId}/favorite", quizH.TeacherFavorite)
					r.Delete("/quizzes/{quizId}/favorite", quizH.TeacherUnfavorite)
					r.Post("/quizzes/{quizId}/duplicate", quizH.TeacherDuplicate)
					r.Patch("/quizzes/{quizId}", quizH.TeacherUpdate)
					r.Delete("/quizzes/{quizId}", quizH.TeacherDelete)
					r.Post("/quizzes/{quizId}/publish", quizH.TeacherPublish)
					r.Post("/quizzes/{quizId}/unpublish", quizH.TeacherUnpublish)
					r.Get("/quizzes/{quizId}/results", quizH.TeacherResults)
					r.Get("/quizzes/{quizId}/response-insights", learningH.QuizInsights)
					r.Get("/learning-summary", responseCache.Wrap(15*time.Second, learningH.TeacherClassSummary))
					r.Get("/class-learning-matrix", responseCache.Wrap(15*time.Second, learningH.TeacherClassMatrix))
					r.Post("/assignments", learningH.CreateAssignment)
					r.Get("/assignments", learningH.ListAssignments)
					r.Get("/follow-up-outcomes", learningH.FollowUpOutcomes)
					r.Patch("/follow-up-outcomes/{assignmentId}/review", learningH.ReviewFollowUp)
					r.Patch("/assignments/{assignmentId}/close", learningH.CloseAssignment)
					// Teacher-panel roadmap (see qwish-teacher-panel/BACKEND_CHANGES.md).
					r.Patch("/assignments/{assignmentId}", learningH.UpdateAssignment)
					r.Get("/assignments/{assignmentId}/recipients", learningH.ListRecipients)
					r.Patch("/assignments/{assignmentId}/recipients", learningH.UpdateRecipients)
					r.Post("/assignments/{assignmentId}/remind", learningH.RemindRecipients)
					// Forms and polls (plans/teacher-forms-events-and-polls.md).
					activityH.OrganiserRoutes(r)
					// Full student profile + portfolio review (plans/student-portfolio-and-achievements.md).
					portfolioH.TeacherRoutes(r)
					r.Get("/support-reviews", teacherH.SupportReviews)
					r.Get("/students/{userId}/attempts/{attemptId}", teacherH.StudentAttempt)
					r.Post("/students/{userId}/parent-summaries", teacherH.CreateParentSummary(cfg.TeacherURL))
					r.Get("/question-bank", teacherH.QuestionBank)
					r.Get("/questions/generation-jobs/{jobId}", teacherH.GenerationJob)
					r.Get("/preferences", teacherH.GetPreferences)
					r.Put("/preferences", teacherH.PutPreferences)
					r.Get("/notification-preferences", teacherH.GetNotificationPrefs)
					r.Put("/notification-preferences", teacherH.PutNotificationPrefs)
					r.Get("/quizzes/{quizId}/questions", quizH.TeacherGetQuestions)
					r.Post("/quizzes/{quizId}/questions", quizH.TeacherAddQuestion)
					r.Patch("/quizzes/{quizId}/questions/order", quizH.TeacherReorderQuestions)
					r.Patch("/quizzes/{quizId}/questions/{questionId}", quizH.TeacherUpdateQuestion)
					r.Delete("/quizzes/{quizId}/questions/{questionId}", quizH.TeacherDeleteQuestion)
					r.Put("/questions/{questionId}/learning-map", learningH.MapQuestion)
					r.Get("/questions/{questionId}/learning-map", learningH.GetQuestionMap)
					r.Post("/misconceptions", learningH.CreateMisconception)
					r.Put("/students/{studentId}/misconceptions/{misconceptionId}/review", learningH.Review)
					r.Get("/students", teacherH.ListStudents)
					r.Get("/students/{userId}", teacherH.GetStudent)
					r.Get("/students/{userId}/learning-evidence", teacherH.StudentLearningEvidence)
					r.Get("/students/{userId}/support", teacherH.GetStudentSupport)
					r.Put("/students/{userId}/support", teacherH.UpdateStudentSupport)
					r.Get("/classes", teacherH.ListClasses)
					r.Post("/classes", teacherH.CreateClass)
					r.Get("/teachers", teacherH.ListInstituteTeachers)
					r.Get("/academic-options", teacherH.AcademicOptions)
					// Roster and co-teacher writes, bounded to classes the teacher is assigned to.
					r.Post("/classes/{classId}/students", enrollmentTeacherH.AddStudent)
					r.Post("/classes/{classId}/invites", enrollmentTeacherH.CreateInvites)
					r.Patch("/classes/{classId}/joining", enrollmentTeacherH.SetJoining)
					r.Get("/classes/{classId}/invites", enrollmentTeacherH.ListInvites)
					r.Delete("/invites/{inviteId}", enrollmentTeacherH.RevokeInvite)
					r.Delete("/classes/{classId}/students/{userId}", enrollmentTeacherH.RemoveStudent)
					r.Post("/classes/{classId}/teachers", teacherH.AddClassTeacher)
					r.Delete("/classes/{classId}/teachers/{userId}", teacherH.RemoveClassTeacher)
					// Class details, edit, archive/reopen, and delete.
					r.Get("/classes/{classId}", teacherH.GetClass)
					r.Patch("/classes/{classId}", teacherH.UpdateClass)
					r.Delete("/classes/{classId}", teacherH.DeleteClass)
					r.Post("/classes/{classId}/end", teacherH.EndClass)
					r.Post("/classes/{classId}/reopen", teacherH.ReopenClass)
					r.Get("/reports/quiz-analytics", responseCache.Wrap(30*time.Second, teacherH.QuizAnalyticsReport))
					r.Get("/reports/student-performance", responseCache.Wrap(30*time.Second, teacherH.StudentPerformanceReport))

					// Analytics. `scope` selects classes or quizzes; the id it
					// filters on always comes from the token.
					// /metrics/catalog precedes /metrics so chi does not read
					// "catalog" as a wildcard segment.
					r.Get("/metrics/catalog", responseCache.Wrap(300*time.Second, teacherMetricsH.Catalog))
					r.Get("/metrics", responseCache.Wrap(30*time.Second, teacherMetricsH.Metrics))
					r.Get("/distributions", responseCache.Wrap(30*time.Second, teacherMetricsH.Distributions))
					r.Get("/activity-heatmap", responseCache.Wrap(30*time.Second, teacherMetricsH.InstitutionActivity))
					r.Get("/points-liability", responseCache.Wrap(30*time.Second, teacherMetricsH.PointsLiability))

					// Dashboard layouts — private to the calling user.
					// /order precedes {layoutId} so chi does not capture
					// "order" as an id.
					r.Get("/dashboard-layouts", userLayoutsH.List)
					r.Post("/dashboard-layouts", userLayoutsH.Create)
					r.Put("/dashboard-layouts/order", userLayoutsH.Reorder)
					r.Patch("/dashboard-layouts/{layoutId}", userLayoutsH.Update)
					r.Delete("/dashboard-layouts/{layoutId}", userLayoutsH.Delete)
				})

				// Upload
				r.Route("/upload", func(r chi.Router) {
					r.Use(mw.RequireRole("teacher", "super_admin", "moderator"))
					r.Use(mw.RateLimitByUser(30, time.Minute))
					r.Post("/image", uploadH.UploadImage)
					r.Post("/video", uploadH.UploadVideo)
					r.Post("/presign", uploadH.PresignUpload)
				})

				// ---- Leadership (Director, Principal, Vice Principal, Dean, HOD) ----
				// Scope comes from staff_role_assignments on every request.
				r.Route("/leadership", func(r chi.Router) {
					r.Use(mw.RequireRole("teacher", "institution_admin"))
					leadershipH.Routes(r)
				})

				// ---- Institution Admin routes ----
				r.Route("/institution", func(r chi.Router) {
					r.Use(mw.RequireRole("institution_admin"))
					curriculumH.InstitutionRoutes(r)
					activityH.OrganiserRoutes(r)
					// Departments and leadership role assignments.
					leadershipH.AdminRoutes(r)
					// Programmes, cohorts, terms and course offerings (migration 097).
					collegeH.InstitutionRoutes(r)
					r.Get("/notices/audiences", noticeH.Audiences)
					r.With(mw.RateLimitByUser(30, time.Hour)).Post("/notices", noticeH.Send)
					r.Get("/notices", noticeH.List)
					portfolioH.InstitutionRoutes(r)
					r.Get("/overview", responseCache.Wrap(15*time.Second, institutionH.Overview))
					r.Get("/classes/attention", responseCache.Wrap(10*time.Second, institutionH.ClassAttention))
					r.Get("/classes/{classId}/attention", responseCache.Wrap(10*time.Second, institutionH.ClassStudentsAttention))
					r.Get("/learning-summary", responseCache.Wrap(15*time.Second, learningH.InstitutionSummary))
					r.Get("/learning-summary/scoped", responseCache.Wrap(15*time.Second, learningH.InstitutionScopedSummary))
					r.Get("/support-summary", responseCache.Wrap(15*time.Second, learningH.InstitutionSupportSummary))
					r.Get("/students", institutionH.ListStudents)
					r.Get("/students/ids", institutionH.ListStudentIDs)
					r.Get("/students/find", institutionH.FindStudents)
					r.Get("/students/explain", institutionH.ExplainStudent)
					r.Get("/action-centre", responseCache.Wrap(10*time.Second, institutionH.ActionCentre))
					r.Put("/action-centre/owner", institutionH.SetActionOwner)
					// Enrollment-addressed routes stay off /students/... so they
					// cannot collide with the existing /students/{userId}/status.
					r.Patch("/enrollments/{enrollmentId}/status", enrollmentInstH.SetStudentStatus)
					r.Post("/enrollments/bulk-status", enrollmentInstH.BulkSetStatus)
					r.Get("/students/{userId}", institutionH.GetStudent)
					r.Patch("/students/{userId}/status", institutionH.UpdateStudentStatus)
					r.Get("/teachers", institutionH.ListTeachers)
					r.Get("/staff", institutionH.ListStaff)
					r.Get("/teachers/counts", institutionH.TeacherCounts)
					r.Get("/teachers/invites", institutionH.ListTeacherInvites)
					r.Post("/teachers/invites/{inviteId}/resend", institutionH.ResendTeacherInvite)
					r.Get("/teachers/{userId}", institutionH.GetTeacher)
					r.Patch("/teachers/{userId}/status", institutionH.UpdateTeacherStatus)
					r.Delete("/teachers/{userId}", institutionH.RemoveTeacher)
					r.Post("/teachers/invite", institutionH.InviteTeacher)
					r.Post("/teachers", institutionH.AddTeacher)
					r.Get("/groups", institutionH.ListGroups)
					r.Post("/groups", institutionH.CreateGroup)
					r.Get("/groups/{groupId}", institutionH.GetGroup)
					r.Get("/invites", enrollmentInstH.ListInstituteInvites)
					r.Post("/invites", enrollmentInstH.CreateInstituteInvites)
					r.Post("/groups/{groupId}/invites", enrollmentInstH.CreateInvites)
					r.Patch("/groups/{groupId}/joining", enrollmentInstH.SetJoining)
					r.Get("/groups/{groupId}/invites", enrollmentInstH.ListInvites)
					r.Delete("/invites/{inviteId}", enrollmentInstH.RevokeInvite)
					r.Patch("/groups/{groupId}", institutionH.UpdateGroup)
					r.Delete("/groups/{groupId}", institutionH.ArchiveGroup)
					r.Post("/groups/{groupId}/reopen", institutionH.ReopenGroup)
					r.Post("/groups/{groupId}/students", institutionH.AddStudentToGroup)
					r.Delete("/groups/{groupId}/students/{userId}", institutionH.RemoveStudentFromGroup)
					r.Post("/groups/{groupId}/teachers", institutionH.AddTeacherToGroup)
					r.Delete("/groups/{groupId}/teachers/{userId}", institutionH.RemoveTeacherFromGroup)
					r.Get("/quizzes", responseCache.Wrap(10*time.Second, quizH.InstitutionList))
					r.Get("/quizzes/{quizId}", quizH.Get)
					r.Get("/reports/student-performance", responseCache.Wrap(30*time.Second, institutionH.StudentPerformanceReport))
					r.Get("/reports/teacher-activity", responseCache.Wrap(30*time.Second, institutionH.TeacherActivityReport))
					r.Get("/reports/quiz-analytics", responseCache.Wrap(30*time.Second, institutionH.QuizAnalyticsReport))
					r.Get("/reports/streak-health", responseCache.Wrap(30*time.Second, institutionH.StreakHealthReport))
					r.Get("/reports/points-summary", responseCache.Wrap(30*time.Second, institutionH.PointsSummaryReport))
					r.Get("/quizzes/{quizId}/results", institutionH.QuizResults)
					r.Get("/settings", institutionH.GetSettings)
					r.Patch("/settings", institutionH.UpdateSettings)
					r.Patch("/settings/point-rules", institutionH.UpdatePointRules)
					r.Get("/audit-log", institutionH.AuditLog)
					r.Get("/setup-checklist", institutionH.SetupChecklist)
					r.Post("/referral-code-reset-request", institutionH.RequestReferralCodeReset)

					// Analytics. Scope is pinned to the caller's institution by
					// the resolver — there is no institution_id parameter here.
					// /metrics/catalog precedes /metrics so chi does not read
					// "catalog" as a wildcard segment.
					r.Get("/metrics/catalog", responseCache.Wrap(300*time.Second, instMetricsH.Catalog))
					r.Get("/metrics", responseCache.Wrap(30*time.Second, instMetricsH.Metrics))
					r.Get("/distributions", responseCache.Wrap(30*time.Second, instMetricsH.Distributions))
					r.Get("/activity-heatmap", responseCache.Wrap(30*time.Second, instMetricsH.InstitutionActivity))
					r.Get("/points-liability", responseCache.Wrap(30*time.Second, instMetricsH.PointsLiability))

					// Dashboard layouts — private to the calling user, so no
					// extra role gate. /order precedes {layoutId} so chi does
					// not capture "order" as an id.
					r.Get("/dashboard-layouts", userLayoutsH.List)
					r.Post("/dashboard-layouts", userLayoutsH.Create)
					r.Put("/dashboard-layouts/order", userLayoutsH.Reorder)
					r.Patch("/dashboard-layouts/{layoutId}", userLayoutsH.Update)
					r.Delete("/dashboard-layouts/{layoutId}", userLayoutsH.Delete)
				})

				// ---- Super Admin routes ----
				r.Route("/admin", func(r chi.Router) {
					r.Use(mw.RequireRole("super_admin", "moderator", "support_agent"))
					// Records console sessions and refuses revoked ones (migration 071).
					r.Use(mw.TrackAdminSessions(pool))

					// Overview (all roles)
					r.Get("/overview", responseCache.Wrap(15*time.Second, adminH.Overview))
					r.Get("/activity-feed", adminH.ActivityFeed)

					// Analytics (all roles, read-only).
					// /metrics/catalog is registered before /metrics so chi does
					// not read "catalog" as a wildcard segment.
					r.Get("/metrics/catalog", responseCache.Wrap(300*time.Second, metricsH.Catalog))
					r.Get("/metrics", responseCache.Wrap(30*time.Second, metricsH.Metrics))
					r.Get("/distributions", responseCache.Wrap(30*time.Second, metricsH.Distributions))
					r.Get("/analytics/trends", analyticsH.Trends)
					r.Get("/analytics/age-gate", analyticsH.AgeGate)
					r.Get("/points-liability", responseCache.Wrap(30*time.Second, metricsH.PointsLiability))

					// Dashboard layouts — private to the calling admin, so no
					// extra role gate. /order precedes {layoutId} so chi does not
					// capture "order" as an id.
					r.Get("/dashboard-layouts", layoutsH.List)
					r.Post("/dashboard-layouts", layoutsH.Create)
					r.Put("/dashboard-layouts/order", layoutsH.Reorder)
					r.Patch("/dashboard-layouts/{layoutId}", layoutsH.Update)
					r.Delete("/dashboard-layouts/{layoutId}", layoutsH.Delete)

					// Demo quizzes (super_admin only): author + play analytics
					r.With(mw.RequireRole("super_admin")).Get("/demo/quizzes", demoH.AdminList)
					r.With(mw.RequireRole("super_admin")).Post("/demo/quizzes", demoH.AdminCreate)
					r.With(mw.RequireRole("super_admin")).Delete("/demo/quizzes/{quizId}", demoH.AdminDelete)
					r.With(mw.RequireRole("super_admin")).Get("/demo/quizzes/{quizId}/analytics", demoH.AdminAnalytics)

					// Cross-institution student tooling. Search is read-only;
					// merge and purge are irreversible, so super_admin only.
					r.Get("/students/search", studentAdminH.Search)
					r.Get("/institutions/{institutionId}/students", institutionH.ListStudentsForAdmin)
					r.With(mw.RequireRole("super_admin")).Post("/students/merge", studentAdminH.Merge)
					r.With(mw.RequireRole("super_admin")).Delete("/students/{userId}/purge", studentAdminH.Purge)

					// Institutions (Super Admin + Moderator read)
					r.Get("/institutions", adminH.ListInstitutions)
					r.With(mw.RequireRole("super_admin")).Post("/institutions", adminH.CreateInstitution)
					r.Get("/institutions/queue", adminH.InstitutionQueue)
					r.Get("/institutions/{institutionId}", adminH.GetInstitution)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/approve", adminH.ApproveInstitution)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/reject", adminH.RejectInstitution)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/suspend", adminH.SuspendInstitution)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/reactivate", adminH.ReactivateInstitution)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/reset-referral-codes", adminH.ResetReferralCodes)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/provision-admin", adminH.ProvisionAdmin)

					// Users
					r.Get("/users", adminH.ListUsers)
					r.Get("/users/{userId}", adminH.GetUser)
					r.Patch("/users/{userId}/suspend", adminH.SuspendUser)
					r.Patch("/users/{userId}/reactivate", adminH.ReactivateUser)
					r.With(mw.RequireRole("super_admin")).Delete("/users/{userId}", adminH.DeleteUser)
					r.With(mw.RequireRole("super_admin")).Post("/users/{userId}/points", adminH.AdjustPoints)
					r.Post("/users/{userId}/impersonate", adminH.Impersonate)
					r.Post("/impersonation/{sessionId}/end", adminH.EndImpersonation)

					// Quizzes moderation
					// /moderation-queue precedes the list so chi does not read
					// "moderation-queue" as a quiz id.
					r.Get("/quizzes/moderation-queue", adminH.ModerationQueue)
					r.Get("/quizzes", adminH.ListQuizzes)
					r.With(mw.RequireRole("super_admin")).Get("/featured-quizzes", responseCache.Wrap(30*time.Second, userH.GetFeaturedQuizzes))
					r.With(mw.RequireRole("super_admin")).Put("/featured-quizzes", userH.SetFeaturedQuizzes)
					r.Get("/quizzes/taxonomy", responseCache.Wrap(300*time.Second, quizH.GetTaxonomy))
					// Platform-authored quizzes are always attributed to the Qwish
					// system account. The service owns author, visibility, publish
					// status, scheduling and question-delivery validation.
					r.With(mw.RequireRole("super_admin")).Post("/quizzes", quizH.AdminCreate)
					r.With(mw.RequireRole("super_admin")).Get("/surveys", surveyH.List)
					r.With(mw.RequireRole("super_admin")).Post("/surveys", surveyH.Create)
					r.With(mw.RequireRole("super_admin")).Get("/surveys/{surveyId}/results", surveyH.Results)
					r.With(mw.RequireRole("super_admin")).Patch("/surveys/{surveyId}/status", surveyH.SetStatus)
					r.With(mw.RequireRole("super_admin")).Get("/quizzes/{quizId}", quizH.AdminGet)
					r.With(mw.RequireRole("super_admin")).Get("/quizzes/{quizId}/ratings", quizH.AdminRatings)
					r.With(mw.RequireRole("super_admin")).Patch("/quizzes/{quizId}", quizH.AdminUpdate)
					r.With(mw.RequireRole("super_admin", "moderator")).Get("/quizzes/{quizId}/behavior", attemptH.BehaviorSummary)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/quizzes/{quizId}/approve", adminH.ApproveQuiz)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/quizzes/{quizId}/reject", adminH.RejectQuiz)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/quizzes/{quizId}/request-edits", adminH.RequestEdits)
					r.With(mw.RequireRole("super_admin")).Post("/quizzes/{quizId}/unpublish", adminH.UnpublishQuiz)

					// Reports
					r.Get("/reports", adminH.ListReports)
					r.Post("/reports/{reportId}/resolve", adminH.ResolveReport)

					// Point economy (super_admin only)
					r.With(mw.RequireRole("super_admin")).Get("/point-economy", adminH.GetPointEconomy)
					r.With(mw.RequireRole("super_admin")).Patch("/point-economy/{key}", adminH.UpdatePointEconomy)

					// Announcements
					r.Get("/announcements", adminH.ListAnnouncements)
					r.With(mw.RequireRole("super_admin")).Get("/institutions/{institutionId}/domains", domainH.List)
					r.With(mw.RequireRole("super_admin")).Post("/institutions/{institutionId}/domains", domainH.Add)
					r.With(mw.RequireRole("super_admin")).Delete("/institutions/{institutionId}/domains/{domain}", domainH.Remove)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/announcements", adminH.CreateAnnouncement)
					r.With(mw.RequireRole("super_admin")).Post("/announcements/{announcementId}/publish", adminH.PublishAnnouncement)
					r.With(mw.RequireRole("super_admin", "moderator")).Patch("/announcements/{announcementId}/retract", adminH.RetractAnnouncement)

					// Promos
					r.Get("/promos", adminH.ListPromos)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/promos", adminH.CreatePromo)
					r.With(mw.RequireRole("super_admin", "moderator")).Patch("/promos/{promoId}", adminH.UpdatePromoStatus)
					r.With(mw.RequireRole("super_admin")).Delete("/promos/{promoId}", adminH.DeletePromo)

					// Brands
					r.Get("/brands", adminH.ListBrands)
					r.With(mw.RequireRole("super_admin")).Post("/brands", adminH.CreateBrand)
					r.With(mw.RequireRole("super_admin")).Post("/brands/{brandId}/approve", adminH.ApproveBrand)
					r.With(mw.RequireRole("super_admin")).Post("/brands/{brandId}/suspend", adminH.SuspendBrand)
					r.With(mw.RequireRole("super_admin")).Post("/brands/{brandId}/reactivate", adminH.ReactivateBrand)
					r.Get("/brands/{brandId}/sponsorship-requests", adminH.ListSponsorshipRequests)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/sponsorship-requests/{requestId}/approve", adminH.ApproveSponsorshipRequest)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/sponsorship-requests/{requestId}/reject", adminH.RejectSponsorshipRequest)

					// Contact form submissions
					r.Get("/contact-submissions", contactH.List)
					r.Post("/contact-submissions/{id}/resolve", contactH.Resolve)
					r.Post("/contact-submissions/{id}/invite", contactH.InviteToApply)

					// Notification log (super_admin only)
					r.With(mw.RequireRole("super_admin")).Get("/notification-log", adminH.ListNotificationLog)

					// Audit log (super_admin only)
					r.With(mw.RequireRole("super_admin")).Get("/audit-log", adminH.AuditLog)

					// Admin account management (super_admin only)
					r.With(mw.RequireRole("super_admin")).Get("/admin-accounts", adminH.ListAdminAccounts)
					r.With(mw.RequireRole("super_admin")).Post("/admin-accounts", adminH.CreateAdminAccount)
					r.With(mw.RequireRole("super_admin")).Patch("/admin-accounts/{adminId}", adminH.UpdateAdminAccount)
					r.With(mw.RequireRole("super_admin")).Delete("/admin-accounts/{adminId}", adminH.DeleteAdminAccount)
					r.With(mw.RequireRole("super_admin")).Post("/admin-accounts/{adminId}/resend", adminH.ResendAdminInvite)
					r.With(mw.RequireRole("super_admin")).Post("/admin-accounts/{adminId}/reset-passkeys", adminH.ResetAdminPasskeys)

					// Console redesign (migration 071)
					r.Get("/health", adminH.Health)
					r.Get("/me/sessions", adminH.MySessions)
					r.Post("/me/sessions/revoke-others", adminH.RevokeOtherSessions)
					r.Post("/me/sessions/{sessionId}/revoke", adminH.RevokeMySession)
					r.Get("/security-policy", adminH.GetSecurityPolicy)
					r.With(mw.RequireRole("super_admin")).Put("/security-policy", adminH.PutSecurityPolicy)
					r.Get("/institutions/{institutionId}/duplicates", adminH.InstitutionDuplicates)
					// Read-only academic setup: departments, roles, years, programmes, curricula, classes.
					r.Get("/institutions/{institutionId}/academics", adminH.InstitutionAcademics)
					r.Get("/institutions/{institutionId}/point-rules", adminH.InstitutionPointRules)
					r.With(mw.RequireRole("super_admin")).Put("/institutions/{institutionId}/multiplier", adminH.SetInstitutionMultiplier)
					r.Get("/students/{userId}/profile", adminH.StudentProfile)
					r.Get("/student-scores", adminH.StudentScores)
					r.Get("/teacher-stats", adminH.TeacherStats)
					r.Get("/users/{userId}/ledger", adminH.UserLedger)
					r.With(mw.RequireRole("super_admin", "moderator")).Get("/reports/{reportId}/evidence", adminH.ReportEvidence)
					r.Patch("/contact-submissions/{id}", adminH.UpdateContactSubmission)
					r.Get("/assignees", adminH.Assignees)
					r.With(mw.RequireRole("super_admin")).Get("/points-reserve", adminH.GetPointsReserve)
					r.With(mw.RequireRole("super_admin")).Put("/points-reserve", adminH.PutPointsReserve)
					r.With(mw.RequireRole("super_admin", "moderator")).Post("/announcements/estimate", adminH.EstimateAnnouncementReach)
					r.With(mw.RequireRole("super_admin")).Patch("/demo/quizzes/{quizId}", demoH.AdminSetLive)
				})
			})
		})
	})

	addr := ":" + cfg.Port
	log.Printf("qwish-backend listening on %s", addr)

	srv := &http.Server{
		Addr:                addr,
		Handler:             r,
		ReadTimeout:         15 * time.Second,
		ReadHeaderTimeout:   5 * time.Second,
		WriteTimeout:        30 * time.Second,
		IdleTimeout:         60 * time.Second,
		MaxHeaderValueCount: 100,
	}

	shutdownDone := make(chan struct{})
	go func() {
		<-ctx.Done()
		draining.Store(true)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			// SSE streams or long cron requests may outlive the drain period.
			log.Printf("HTTP shutdown: %v; closing remaining connections", err)
			_ = srv.Close()
		}
		close(shutdownDone)
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-shutdownDone
}

// buildOriginSet parses a comma-separated ALLOWED_ORIGINS value.
// Returns nil when the value is "*" (wildcard).
func buildOriginSet(raw string) map[string]bool {
	if raw == "" || raw == "*" {
		return nil
	}
	set := map[string]bool{}
	for _, o := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}
