package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/qwish/backend/internal/jsonx"
	"github.com/qwish/backend/internal/middleware"
)

// OnboardingClaimer applies a pre-signup calibration session to a new account.
// An interface so auth does not import the onboarding session package.
type OnboardingClaimer interface {
	Claim(ctx context.Context, sessionID, userID string) error
}

// WelcomeSender delivers the post-signup email without coupling auth to the
// notification package.
type WelcomeSender interface {
	SendUserWelcome(ctx context.Context, to, name, appURL string) error
}

// POST /api/v1/auth/recruiter-test-login. Registered only outside production
// when an explicit secret is configured.
func (h *Handler) RecruiterTestLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Secret string `json:"secret"`
		Email  string `json:"email"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	want := h.svc.cfg.RecruiterTestLoginSecret
	if want == "" || len(req.Secret) != len(want) || subtle.ConstantTimeCompare([]byte(req.Secret), []byte(want)) != 1 {
		middleware.Unauthorized(w)
		return
	}
	email := h.svc.cfg.RecruiterTestLoginEmail
	if email == "" {
		email = req.Email
	}
	if email == "" {
		middleware.BadRequest(w, "test recruiter email is not configured")
		return
	}
	access, refresh, err := h.svc.MintRecruiterTestSession(r.Context(), email)
	if err != nil {
		middleware.Error(w, http.StatusForbidden, "TEST_RECRUITER_UNAVAILABLE", "configured test recruiter is not an active organisation member")
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"access_token": access, "refresh_token": refresh})
}

// SetOnboardingClaimer wires the claim path. Optional — unset means signup
// ignores any session id it is handed.
func (h *Handler) SetOnboardingClaimer(c OnboardingClaimer) { h.onboardingClaimer = c }

// SetWelcomeSender wires optional post-signup email delivery.
func (h *Handler) SetWelcomeSender(sender WelcomeSender) { h.welcomeSender = sender }

type Handler struct {
	svc               *Service
	onboardingClaimer OnboardingClaimer
	welcomeSender     WelcomeSender
}

func NewHandler(svc *Service) *Handler {
	return &Handler{svc: svc}
}

// POST /api/v1/auth/send-otp
// Sends a 6-digit OTP to the given email. Always returns success to prevent enumeration.
func (h *Handler) SendOTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		middleware.BadRequest(w, "email is required")
		return
	}
	email := NormalizeEmail(req.Email)
	// The review account has no mailbox and its code is fixed in the
	// environment, so there is nothing to send and a send would only bounce.
	if h.svc.IsDemoLoginEmail(email) {
		middleware.JSON(w, http.StatusOK, map[string]string{"message": "OTP sent"})
		return
	}
	// Do not query local identities here. Account state is disclosed only after
	// the OTP proves control of the address in VerifyOTP.
	if err := h.svc.SupabaseSendOTP(r.Context(), email); err != nil {
		// Email addresses are PII; keep them out of application logs.
		log.Printf("auth: send-otp upstream failure: %v", err)
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "OTP sent"})
}

// POST /api/v1/auth/verify-otp
// Verifies the OTP and returns tokens. Does not create a profile.
// is_new_user=true means the client should redirect to the create-profile step.
func (h *Handler) VerifyOTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		OTP   string `json:"otp"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	if req.Email == "" || req.OTP == "" {
		middleware.BadRequest(w, "email and otp are required")
		return
	}

	email := NormalizeEmail(req.Email)

	// uid and verifiedEmail are the address this session proved it owns,
	// whichever path proved it; the tokens come from whoever minted them.
	var uid, verifiedEmail, accessToken, refreshToken string
	if h.svc.IsDemoLogin(email, req.OTP) {
		// Store-review login. Logged because it is the one way into the app
		// that no mailbox gates.
		var demoErr error
		uid, accessToken, refreshToken, demoErr = h.svc.MintDemoSession(r.Context(), email)
		if demoErr != nil {
			// Almost always "not seeded yet": the configured address has no
			// learner row. Answer exactly like a bad code, so the endpoint
			// stays silent about which address is special.
			log.Printf("auth: demo login unavailable, review account is not a seeded learner: %v", demoErr)
			middleware.Error(w, http.StatusUnauthorized, "INVALID_OTP", "invalid or expired OTP")
			return
		}
		verifiedEmail = email
		log.Printf("auth: store-review demo login accepted")
	} else {
		authResp, err := h.svc.SupabaseVerifyOTP(r.Context(), email, req.OTP)
		if err != nil {
			middleware.Error(w, http.StatusUnauthorized, "INVALID_OTP", "invalid or expired OTP")
			return
		}
		// Use the provider-returned address, not the request body, for UID
		// repair: Supabase has just verified that this UID controls it.
		uid, verifiedEmail = authResp.User.ID, authResp.User.Email
		accessToken, refreshToken = authResp.AccessToken, authResp.RefreshToken
	}

	if uid == "" {
		middleware.InternalError(w)
		return
	}

	existingUser, err := h.svc.GetUserForLogin(r.Context(), uid, verifiedEmail)
	if err == nil {
		if h.rejectAppLogin(w, r, existingUser.Role, existingUser.Email) {
			return
		}
		// Organisation policy: once passkeys are required, an administrator who
		// has one must use it. Admins without a passkey can still use a code so
		// they can enrol one — refusing them would lock them out.
		required, policyErr := h.svc.PasskeyRequiredForAdmin(r.Context(), uid)
		if policyErr != nil {
			middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
			return
		}
		if required {
			middleware.Error(w, http.StatusForbidden, "PASSKEY_REQUIRED",
				"your organisation requires administrators to sign in with a passkey")
			return
		}

		if !middleware.AuthorizeUserStatus(w, existingUser.Role, existingUser.Status) {
			return
		}
		// The institution has to travel with the sign-in: the client caches
		// this user and does not re-read the profile on later launches, so a
		// payload without it reads as "joined nothing" on every new device.
		instName := ""
		if existingUser.InstitutionID != nil {
			instName = h.svc.GetInstitutionName(r.Context(), *existingUser.InstitutionID)
		}
		h.svc.recordSignIn(r.Context(), existingUser.ID, "email_code", r)
		middleware.JSON(w, http.StatusOK, map[string]interface{}{
			"user":          userPayload(existingUser, instName),
			"access_token":  accessToken,
			"refresh_token": refreshToken,
			"is_new_user":   false,
		})
		return
	}

	// Not in users — check admin_accounts (invited admins have no users row)
	if admin, aerr := h.svc.GetAdminForLogin(r.Context(), uid, req.Email); aerr == nil {
		if h.rejectAppLogin(w, r, admin.Role, admin.Email) {
			return
		}
		// Organisation policy: once passkeys are required, an administrator who
		// has one must use it. Admins without a passkey can still use a code so
		// they can enrol one — refusing them would lock them out.
		required, policyErr := h.svc.PasskeyRequiredForAdmin(r.Context(), uid)
		if policyErr != nil {
			middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
			return
		}
		if required {
			middleware.Error(w, http.StatusForbidden, "PASSKEY_REQUIRED",
				"your organisation requires administrators to sign in with a passkey")
			return
		}

		switch admin.Status {
		case "active":
			// proceed
		case "pending", "invite_failed":
			// First successful OTP = invite accepted. Promote to active so the
			// admin isn't blocked before reaching the middleware that would.
			if !h.activateAdminForLogin(w, r, admin.ID) {
				return
			}
		default: // suspended (deleted rows excluded by GetAdminForLogin)
			middleware.Error(w, http.StatusForbidden, "ACCOUNT_SUSPENDED", "account is suspended")
			return
		}
		middleware.JSON(w, http.StatusOK, map[string]interface{}{
			"user": map[string]interface{}{
				"id":           admin.ID,
				"full_name":    admin.Name,
				"display_name": admin.Name,
				"email":        admin.Email,
				"role":         admin.Role,
			},
			"access_token":  accessToken,
			"refresh_token": refreshToken,
			"is_new_user":   false,
		})
		return
	}

	// New user — return tokens so they can call create-profile next
	middleware.JSON(w, http.StatusOK, map[string]interface{}{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"is_new_user":   true,
	})
}

// POST /api/v1/auth/create-profile
// Creates a profile for a newly verified user. Requires auth.
// Body: { full_name, date_of_birth?, referral_code? }
func (h *Handler) CreateProfile(w http.ResponseWriter, r *http.Request) {
	var req struct {
		FullName          string `json:"full_name"`
		DateOfBirth       string `json:"date_of_birth"` // YYYY-MM-DD, neutral age screen; older apps omit it
		ReferralCode      string `json:"referral_code"`
		InviteToken       string `json:"invite_token"`       // teacher email-invite token
		OnboardingSession string `json:"onboarding_session"` // pre-signup calibration
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	if req.FullName == "" {
		middleware.BadRequest(w, "full_name is required")
		return
	}
	var dob *time.Time
	if req.DateOfBirth != "" {
		d, err := ParseDateOfBirth(req.DateOfBirth, time.Now().UTC())
		if err != nil {
			middleware.BadRequest(w, ErrInvalidDateOfBirth.Error())
			return
		}
		eval := EvaluateAgeGate(d, time.Now().UTC())
		if recErr := h.svc.RecordAgeGateEvent(r.Context(), r.Header.Get("X-Qwish-Client"), "create_profile", eval); recErr != nil {
			log.Printf("CreateProfile: record age_gate_event failed: %v", recErr)
		}
		if !eval.Allowed {
			middleware.Error(w, http.StatusForbidden, "AGE_RESTRICTED",
				"Qwish is only available to users aged 18 or older.")
			return
		}
		dob = &d
	}

	uid := middleware.GetSupabaseUID(r)
	email := middleware.GetEmail(r)
	if IsDisposableEmail(email) {
		middleware.Error(w, http.StatusUnprocessableEntity, "DISPOSABLE_EMAIL",
			"temporary email addresses cannot be used to create an account")
		return
	}

	var instID *string
	role := "student"
	// Teachers who self-join via a referral code must be verified by their
	// institution before they can sign in; everyone else is active immediately.
	// Invited teachers (invite_token) are pre-vetted, so they stay active.
	status := "active"
	var acceptedInviteID string
	switch {
	case req.InviteToken != "":
		inv, err := h.svc.GetTeacherInviteByToken(r.Context(), req.InviteToken)
		if err != nil {
			middleware.NotFound(w, "invite")
			return
		}
		if inv.Status != "pending" {
			middleware.Error(w, http.StatusGone, "INVITE_"+strings.ToUpper(inv.Status),
				"this invite is "+inv.Status)
			return
		}
		// The invite is bound to the email it was sent to; the authenticated
		// Supabase session must match it.
		if !strings.EqualFold(inv.Email, email) {
			middleware.Error(w, http.StatusForbidden, "INVITE_EMAIL_MISMATCH",
				"this invite was issued for a different email address")
			return
		}
		instID = &inv.InstitutionID
		role = "teacher"
		acceptedInviteID = inv.ID
	case req.ReferralCode != "":
		id, assignedRole, err := h.svc.FindInstitutionByReferralCode(r.Context(), req.ReferralCode)
		if err != nil {
			middleware.BadRequest(w, "invalid or inactive referral code")
			return
		}
		if assignedRole == "student" {
			middleware.Error(w, 409, "JOIN_FLOW_REQUIRED", "Create your account without a referral code, then join your class with its class code.")
			return
		}
		instID = &id
		role = assignedRole
		if role == "teacher" {
			status = "pending"
		}
	}

	// One address is one Qwish account. Checked here so the caller gets a
	// sentence naming where the address already lives, rather than the
	// trigger's generic conflict.
	if taken := h.svc.EmailIdentity(r.Context(), email); taken != nil {
		middleware.Error(w, http.StatusConflict, "EMAIL_ALREADY_REGISTERED", taken.Human())
		return
	}

	if r.Header.Get("X-Qwish-Client") == "numpie" && role != "student" && role != "parent" {
		middleware.Error(w, http.StatusForbidden, "APP_LOGIN_DENIED", "Login failed")
		return
	}
	newUser, err := h.svc.CreateUser(r.Context(), uid, req.FullName, email, role, instID, status, dob)
	if err != nil {
		// Lost the race to a concurrent signup between the check above and this
		// insert. The trigger is the authority, and it names itself.
		if IsEmailTakenErr(err) {
			middleware.Error(w, http.StatusConflict, "EMAIL_ALREADY_REGISTERED",
				"That email is already registered to a Qwish account. One email address can hold one Qwish account.")
			return
		}
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			middleware.Error(w, http.StatusConflict, "USER_ALREADY_EXISTS", "profile already created")
			return
		}
		log.Printf("CreateProfile: CreateUser error: %v", err)
		middleware.InternalError(w)
		return
	}

	if acceptedInviteID != "" {
		if err := h.svc.MarkTeacherInviteAccepted(r.Context(), acceptedInviteID); err != nil {
			log.Printf("CreateProfile: failed to mark teacher invite %s accepted: %v", acceptedInviteID, err)
		}
	}

	// Apply the pre-signup calibration: language, topics, and the quiz played
	// before the account existed. Best-effort, like the enrollment above — a
	// stale or expired session must not cost the user their account.
	if req.OnboardingSession != "" && h.onboardingClaimer != nil {
		if err := h.onboardingClaimer.Claim(r.Context(), req.OnboardingSession, newUser.ID); err != nil {
			log.Printf("CreateProfile: onboarding claim for %s: %v", newUser.ID, err)
		}
	}

	// The users row now exists, so this is a genuine first-time signup. Email
	// delivery is best-effort: a provider outage must not fail account creation.
	if h.welcomeSender != nil {
		if err := h.welcomeSender.SendUserWelcome(r.Context(), newUser.Email, newUser.DisplayName, h.svc.cfg.AppURL); err != nil {
			log.Printf("CreateProfile: welcome email to user %s failed: %v", newUser.ID, err)
		}
	}

	instName := ""
	if instID != nil {
		instName = h.svc.GetInstitutionName(r.Context(), *instID)
	}

	middleware.JSON(w, http.StatusCreated, map[string]interface{}{
		"user": userPayload(&newUser, instName),
		// Pending teachers can't enter the panel until their institution verifies them.
		"requires_verification": newUser.Status == "pending",
	})
}

// GET /api/v1/auth/teacher-invite?token=<token>
// Public. Lets the teacher-signup page validate an invite link and prefill the
// form. Returns the invite's email, optional name, institution and status.
func (h *Handler) GetTeacherInvite(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	if token == "" {
		middleware.BadRequest(w, "token is required")
		return
	}
	inv, err := h.svc.GetTeacherInviteByToken(r.Context(), token)
	if err != nil {
		middleware.NotFound(w, "invite")
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]interface{}{
		"email":            inv.Email,
		"name":             inv.Name,
		"institution_name": inv.InstitutionName,
		"status":           inv.Status,
		"expires_at":       inv.ExpiresAt,
	})
}

// POST /api/v1/auth/refresh
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil || req.RefreshToken == "" {
		middleware.BadRequest(w, "refresh_token is required")
		return
	}

	// Passkey sessions are minted by us, not Supabase — renew them locally.
	// Try the admin passkey path, then the user (teacher) passkey path.
	// Non-passkey tokens fall through to the Supabase refresh path below.
	if sub, gen, ok := h.svc.PasskeyRefreshSubject(req.RefreshToken); ok {
		if access, refresh, ok := h.svc.TryPasskeyRefresh(r.Context(), req.RefreshToken); ok {
			if h.rejectAppRefresh(w, r, sub) {
				return
			}
			middleware.JSON(w, http.StatusOK, map[string]interface{}{
				"access_token":  access,
				"refresh_token": refresh,
			})
			return
		}
		if access, refresh, ok := h.svc.TryUserPasskeyRefresh(r.Context(), sub, gen); ok {
			if h.rejectAppRefresh(w, r, sub) {
				return
			}
			middleware.JSON(w, http.StatusOK, map[string]interface{}{
				"access_token":  access,
				"refresh_token": refresh,
			})
			return
		}
		middleware.Error(w, http.StatusUnauthorized, "INVALID_TOKEN", "invalid or expired refresh token")
		return
	}

	authResp, err := h.svc.SupabaseRefresh(r.Context(), req.RefreshToken)
	if err != nil {
		if refreshTokenRejected(err) {
			middleware.Error(w, http.StatusUnauthorized, "INVALID_TOKEN", "invalid or expired refresh token")
			return
		}
		log.Printf("auth: refresh: supabase unavailable: %v", err)
		middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
		return
	}

	if u, lookupErr := h.svc.GetUserBySupabaseUID(r.Context(), authResp.User.ID); lookupErr == nil {
		if !middleware.AuthorizeUserStatus(w, u.Role, u.Status) {
			return
		}
	} else if !errors.Is(lookupErr, pgx.ErrNoRows) {
		middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
		return
	}
	required, policyErr := h.svc.PasskeyRequiredForAdmin(r.Context(), authResp.User.ID)
	if policyErr != nil {
		middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
		return
	}
	if required {
		middleware.Error(w, http.StatusForbidden, "PASSKEY_REQUIRED", "sign in with a passkey")
		return
	}

	if h.rejectAppRefresh(w, r, authResp.User.ID) {
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]interface{}{
		"access_token":  authResp.AccessToken,
		"refresh_token": authResp.RefreshToken,
	})
}

// POST /api/v1/auth/logout
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	token := ""
	if auth := r.Header.Get("Authorization"); len(auth) > 7 {
		token = auth[7:]
	}
	h.svc.SupabaseLogout(r.Context(), token)
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "logged out"})
}

// POST /api/v1/auth/sessions/revoke-all
//
// Ends every session for the caller on every device, including passkey sessions,
// by bumping their token generation. Needed because /auth/logout cannot do this:
// it forwards to Supabase, which never issued a passkey session, so a passkey
// refresh token would otherwise stay valid for its full 30 days.
func (h *Handler) RevokeAllSessions(w http.ResponseWriter, r *http.Request) {
	// GetAdminID is set only for admin_accounts identities; GetUserID is set for
	// both, so the admin case has to be tested first.
	if adminID := middleware.GetAdminID(r); adminID != "" {
		if err := h.svc.RevokeAdminSessions(r.Context(), adminID); err != nil {
			log.Printf("auth: revoke-all for admin %s: %v", adminID, err)
			middleware.InternalError(w)
			return
		}
		middleware.JSON(w, http.StatusOK, map[string]string{"message": "all sessions revoked"})
		return
	}

	userID := middleware.GetUserID(r)
	if userID == "" {
		middleware.Unauthorized(w)
		return
	}
	if err := h.svc.RevokeUserSessions(r.Context(), userID); err != nil {
		log.Printf("auth: revoke-all for user %s: %v", userID, err)
		middleware.InternalError(w)
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "all sessions revoked"})
}

// PATCH /api/v1/auth/referral-code
func (h *Handler) UpdateReferralCode(w http.ResponseWriter, r *http.Request) {
	role := middleware.GetRole(r)
	if role != "student" && role != "teacher" && role != "institution_admin" {
		middleware.Error(w, http.StatusForbidden, "JOIN_ROLE", "This account cannot join an institute.")
		return
	}
	var req struct {
		ReferralCode string `json:"referral_code"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil || req.ReferralCode == "" {
		middleware.BadRequest(w, "referral_code is required")
		return
	}

	if err := h.svc.UpdateUserInstitution(r.Context(), middleware.GetUserID(r), req.ReferralCode); err != nil {
		middleware.Error(w, 409, "JOIN_FLOW_REQUIRED", "Use Join a class to request institute membership or a transfer. Referral codes cannot change your account role.")
		return
	}

	middleware.JSON(w, http.StatusOK, map[string]string{"message": "institution updated"})
}

// A stale login lookup must not reactivate an account suspended concurrently.
func (h *Handler) activateAdminForLogin(w http.ResponseWriter, r *http.Request, id string) bool {
	activated, err := h.svc.ActivateAdmin(r.Context(), id)
	if err != nil {
		middleware.Error(w, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "authentication is temporarily unavailable")
		return false
	}
	if !activated {
		middleware.Error(w, http.StatusForbidden, "ACCOUNT_UNAVAILABLE", "account status changed; sign in again")
		return false
	}
	return true
}
