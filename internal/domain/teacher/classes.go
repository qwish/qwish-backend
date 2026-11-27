package teacher

import (
	"crypto/rand"
	"math/big"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	qdb "github.com/qwish/backend/internal/db"
	"github.com/qwish/backend/internal/jsonx"
	"github.com/qwish/backend/internal/middleware"
)

const classCodeCharset = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func generateClassCode(n int) string {
	b := make([]byte, n)
	max := big.NewInt(int64(len(classCodeCharset)))
	for i := range b {
		num, err := rand.Int(rand.Reader, max)
		if err != nil {
			b[i] = classCodeCharset[0]
			continue
		}
		b[i] = classCodeCharset[num.Int64()]
	}
	return string(b)
}

func classLabelTooLong(vals ...*string) bool {
	for _, v := range vals {
		if v != nil && utf8.RuneCountInString(strings.TrimSpace(*v)) > 40 {
			return true
		}
	}
	return false
}

func nullableUUID(v *string) (*string, bool) {
	if v == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*v)
	if trimmed == "" {
		empty := ""
		return &empty, true
	}
	if _, err := uuid.Parse(trimmed); err != nil {
		return nil, false
	}
	return &trimmed, true
}

func (h *Handler) validateOptionalClassRefs(r *http.Request, instID string, deptID, cohortID, termID *string) (string, bool) {
	if deptID != nil && *deptID != "" {
		var ok bool
		if err := h.db.QueryRow(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM departments WHERE id=$1 AND institution_id=$2 AND archived_at IS NULL)`,
			*deptID, instID).Scan(&ok); err != nil || !ok {
			return "department not found in this institute", false
		}
	}
	if cohortID != nil && *cohortID != "" {
		var ok bool
		if err := h.db.QueryRow(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM cohorts WHERE id=$1 AND institution_id=$2 AND archived_at IS NULL)`,
			*cohortID, instID).Scan(&ok); err != nil || !ok {
			return "cohort not found in this institute", false
		}
	}
	if termID != nil && *termID != "" {
		var ok bool
		if err := h.db.QueryRow(r.Context(),
			`SELECT EXISTS(SELECT 1 FROM academic_terms WHERE id=$1 AND institution_id=$2)`,
			*termID, instID).Scan(&ok); err != nil || !ok {
			return "term not found in this institute", false
		}
	}
	return "", true
}

// POST /api/v1/teacher/classes — teacher creates a class in their institute
// and is assigned as its initial owner in group_teachers.
func (h *Handler) CreateClass(w http.ResponseWriter, r *http.Request) {
	teacherID := middleware.GetUserID(r)
	instID := middleware.GetInstitutionID(r)
	if instID == "" {
		middleware.Error(w, http.StatusForbidden, "NO_INSTITUTION", "Join an institution before creating a class.")
		return
	}

	var req struct {
		Name           string  `json:"name"`
		Description    *string `json:"description"`
		Grade          *string `json:"grade"`
		Section        *string `json:"section"`
		DepartmentID   *string `json:"department_id"`
		CohortID       *string `json:"cohort_id"`
		TermID         *string `json:"term_id"`
		JoiningEnabled *bool   `json:"joining_enabled"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		middleware.BadRequest(w, "name is required")
		return
	}
	name := strings.TrimSpace(req.Name)
	if utf8.RuneCountInString(name) > 120 {
		middleware.BadRequest(w, "name must be 120 characters or fewer")
		return
	}
	if classLabelTooLong(req.Grade, req.Section) {
		middleware.BadRequest(w, "grade and section must be 40 characters or fewer")
		return
	}
	deptID, ok1 := nullableUUID(req.DepartmentID)
	cohortID, ok2 := nullableUUID(req.CohortID)
	termID, ok3 := nullableUUID(req.TermID)
	if !ok1 || !ok2 || !ok3 {
		middleware.BadRequest(w, "invalid department_id, cohort_id, or term_id")
		return
	}
	if msg, ok := h.validateOptionalClassRefs(r, instID, deptID, cohortID, termID); !ok {
		middleware.BadRequest(w, msg)
		return
	}

	joining := true
	if req.JoiningEnabled != nil {
		joining = *req.JoiningEnabled
	}

	tx, err := h.db.Begin(r.Context())
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer tx.Rollback(r.Context())

	var id, code, kind string
	var outGrade, outSection, outDesc, outDept, outCohort, outTerm, outCreatedBy *string
	var createdAt any
	inviteCode := generateClassCode(8)
	err = tx.QueryRow(r.Context(), `
		INSERT INTO groups (
			institution_id, name, description, invite_code, grade, section,
			kind, department_id, cohort_id, term_id, joining_enabled, created_by
		)
		VALUES (
			$1, $2, NULLIF(btrim($3),''), $4, NULLIF(btrim($5),''), NULLIF(btrim($6),''),
			'class', NULLIF($7,'')::uuid, NULLIF($8,'')::uuid, NULLIF($9,'')::uuid, $10, $11::uuid
		)
		RETURNING id::text, invite_code, created_at, description, grade, section, kind,
		          joining_enabled, department_id::text, cohort_id::text, term_id::text, created_by::text`,
		instID, name, req.Description, inviteCode, req.Grade, req.Section,
		deptID, cohortID, termID, joining, teacherID,
	).Scan(&id, &code, &createdAt, &outDesc, &outGrade, &outSection, &kind,
		&joining, &outDept, &outCohort, &outTerm, &outCreatedBy)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if _, err = tx.Exec(r.Context(), `INSERT INTO group_teachers (group_id, user_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, id, teacherID); err != nil {
		middleware.InternalError(w)
		return
	}
	if _, err = tx.Exec(r.Context(), `INSERT INTO audit_log (admin_id, admin_name, admin_role, action_type, target_type, target_id, reason, institution_id)
		SELECT id, COALESCE(display_name,''), role, 'create_group', 'group', $2, $3, $4::uuid FROM users WHERE id=$1`,
		teacherID, id, name, instID); err != nil {
		middleware.InternalError(w)
		return
	}
	if err = tx.Commit(r.Context()); err != nil {
		middleware.InternalError(w)
		return
	}

	middleware.JSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"name":            name,
		"description":     outDesc,
		"invite_code":     code,
		"grade":           outGrade,
		"section":         outSection,
		"kind":            kind,
		"joining_enabled": joining,
		"department_id":   outDept,
		"cohort_id":       outCohort,
		"term_id":         outTerm,
		"created_by":      outCreatedBy,
		"created_at":      createdAt,
		"student_count":   0,
	})
}

// PATCH /api/v1/teacher/classes/{classId} — edits any class detail for an
// assigned teacher. Omitted fields stay unchanged; empty optional strings clear them.
func (h *Handler) UpdateClass(w http.ResponseWriter, r *http.Request) {
	teacherID := middleware.GetUserID(r)
	instID := middleware.GetInstitutionID(r)
	classID := chi.URLParam(r, "classId")

	var req struct {
		Name           *string `json:"name"`
		Description    *string `json:"description"`
		Grade          *string `json:"grade"`
		Section        *string `json:"section"`
		DepartmentID   *string `json:"department_id"`
		CohortID       *string `json:"cohort_id"`
		TermID         *string `json:"term_id"`
		JoiningEnabled *bool   `json:"joining_enabled"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" {
			middleware.BadRequest(w, "name cannot be empty")
			return
		}
		if utf8.RuneCountInString(trimmed) > 120 {
			middleware.BadRequest(w, "name must be 120 characters or fewer")
			return
		}
		req.Name = &trimmed
	}
	if classLabelTooLong(req.Grade, req.Section) {
		middleware.BadRequest(w, "grade and section must be 40 characters or fewer")
		return
	}
	deptID, ok1 := nullableUUID(req.DepartmentID)
	cohortID, ok2 := nullableUUID(req.CohortID)
	termID, ok3 := nullableUUID(req.TermID)
	if !ok1 || !ok2 || !ok3 {
		middleware.BadRequest(w, "invalid department_id, cohort_id, or term_id")
		return
	}
	if msg, ok := h.validateOptionalClassRefs(r, instID, deptID, cohortID, termID); !ok {
		middleware.BadRequest(w, msg)
		return
	}

	tag, err := h.db.Exec(r.Context(), `UPDATE groups g SET
		name=COALESCE($1, g.name),
		description=CASE WHEN $2::text IS NULL THEN g.description ELSE NULLIF(btrim($2),'') END,
		grade=CASE WHEN $3::text IS NULL THEN g.grade ELSE NULLIF(btrim($3),'') END,
		section=CASE WHEN $4::text IS NULL THEN g.section ELSE NULLIF(btrim($4),'') END,
		department_id=CASE WHEN $5::text IS NULL THEN g.department_id WHEN $5='' THEN NULL ELSE $5::uuid END,
		cohort_id=CASE WHEN $6::text IS NULL THEN g.cohort_id WHEN $6='' THEN NULL ELSE $6::uuid END,
		term_id=CASE WHEN $7::text IS NULL THEN g.term_id WHEN $7='' THEN NULL ELSE $7::uuid END,
		joining_enabled=COALESCE($8, g.joining_enabled)
		WHERE g.id=$9 AND g.institution_id=NULLIF($10,'')::uuid AND g.kind='class'
		  AND EXISTS(SELECT 1 FROM group_teachers gt WHERE gt.group_id=g.id AND gt.user_id=$11)`,
		req.Name, req.Description, req.Grade, req.Section,
		deptID, cohortID, termID, req.JoiningEnabled,
		classID, instID, teacherID)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.NotFound(w, "class")
		return
	}
	logClassAudit(r, h.db, "update_group", classID)
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "class updated"})
}

// DELETE /api/v1/teacher/classes/{classId} — permanently deletes a class if it
// has no academic history (quizzes, assignments, curricula, offerings, attempts).
func (h *Handler) DeleteClass(w http.ResponseWriter, r *http.Request) {
	teacherID := middleware.GetUserID(r)
	instID := middleware.GetInstitutionID(r)
	classID := chi.URLParam(r, "classId")

	tx, err := h.db.Begin(r.Context())
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer tx.Rollback(r.Context())

	var name string
	err = tx.QueryRow(r.Context(), `SELECT g.name FROM groups g
		WHERE g.id=$1 AND g.institution_id=NULLIF($2,'')::uuid AND g.kind='class'
		  AND EXISTS(SELECT 1 FROM group_teachers gt WHERE gt.group_id=g.id AND gt.user_id=$3)
		FOR UPDATE`, classID, instID, teacherID).Scan(&name)
	if err == pgx.ErrNoRows {
		middleware.NotFound(w, "class")
		return
	}
	if err != nil {
		middleware.InternalError(w)
		return
	}

	var hasHistory bool
	err = tx.QueryRow(r.Context(), `SELECT (
		EXISTS(SELECT 1 FROM quizzes WHERE group_id=$1 AND deleted_at IS NULL)
		OR EXISTS(SELECT 1 FROM learning_assignments WHERE group_id=$1)
		OR EXISTS(SELECT 1 FROM class_curricula WHERE group_id=$1)
		OR EXISTS(SELECT 1 FROM offering_groups WHERE group_id=$1)
		OR EXISTS(SELECT 1 FROM quiz_attempts WHERE legacy_group_id=$1)
	)`, classID).Scan(&hasHistory)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if hasHistory {
		middleware.Error(w, http.StatusConflict, "CLASS_HAS_HISTORY",
			"This class has assignments, curricula, or quiz history. Archive (end) the class instead.")
		return
	}

	// Clear group_students before deleting groups so record_membership_history trigger runs before group disappears.
	if _, err = tx.Exec(r.Context(), `DELETE FROM group_students WHERE group_id=$1`, classID); err != nil {
		middleware.InternalError(w)
		return
	}
	if _, err = tx.Exec(r.Context(), `DELETE FROM groups WHERE id=$1`, classID); err != nil {
		middleware.Error(w, http.StatusConflict, "CLASS_HAS_HISTORY",
			"This class has linked records. Archive (end) the class instead.")
		return
	}
	if _, err = tx.Exec(r.Context(), `INSERT INTO audit_log (admin_id, admin_name, admin_role, action_type, target_type, target_id, reason, institution_id)
		SELECT id, COALESCE(display_name,''), role, 'delete_group', 'group', $2, $3, NULLIF($4,'')::uuid FROM users WHERE id=$1`,
		teacherID, classID, name, instID); err != nil {
		middleware.InternalError(w)
		return
	}
	if err = tx.Commit(r.Context()); err != nil {
		middleware.InternalError(w)
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "class deleted"})
}

// GET /api/v1/teacher/teachers — active teachers in the same institution for co-teacher assignment.
func (h *Handler) ListInstituteTeachers(w http.ResponseWriter, r *http.Request) {
	instID := middleware.GetInstitutionID(r)
	if instID == "" {
		middleware.JSON(w, http.StatusOK, []any{})
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	rows, err := h.db.Query(r.Context(), `
		SELECT id::text, COALESCE(NULLIF(display_name,''), full_name, ''), email
		FROM users
		WHERE institution_id=$1 AND role='teacher' AND status='active' AND deleted_at IS NULL
		  AND ($2 = '' OR display_name ILIKE '%'||$2||'%' OR full_name ILIKE '%'||$2||'%' OR email ILIKE '%'||$2||'%')
		ORDER BY 2, 1 LIMIT 200`, instID, search)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer rows.Close()
	type teacherSummary struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
	}
	out := []teacherSummary{}
	for rows.Next() {
		var t teacherSummary
		if err := rows.Scan(&t.ID, &t.DisplayName, &t.Email); err == nil {
			out = append(out, t)
		}
	}
	middleware.JSON(w, http.StatusOK, out)
}

// GET /api/v1/teacher/academic-options — optional departments, cohorts, and terms for class forms.
func (h *Handler) AcademicOptions(w http.ResponseWriter, r *http.Request) {
	instID := middleware.GetInstitutionID(r)
	if instID == "" {
		middleware.JSON(w, http.StatusOK, map[string]any{
			"departments": []any{}, "cohorts": []any{}, "terms": []any{},
		})
		return
	}
	type option struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	depts := []option{}
	if rows, err := h.db.Query(r.Context(), `SELECT id::text, name FROM departments WHERE institution_id=$1 AND archived_at IS NULL ORDER BY name`, instID); err == nil {
		for rows.Next() {
			var o option
			if rows.Scan(&o.ID, &o.Name) == nil {
				depts = append(depts, o)
			}
		}
		rows.Close()
	}
	cohorts := []option{}
	if rows, err := h.db.Query(r.Context(), `SELECT c.id::text, p.code || ' ' || c.admission_year::text
		FROM cohorts c JOIN programmes p ON p.id=c.programme_id
		WHERE c.institution_id=$1 AND c.archived_at IS NULL ORDER BY c.admission_year DESC, p.code`, instID); err == nil {
		for rows.Next() {
			var o option
			if rows.Scan(&o.ID, &o.Name) == nil {
				cohorts = append(cohorts, o)
			}
		}
		rows.Close()
	}
	terms := []option{}
	if rows, err := h.db.Query(r.Context(), `SELECT t.id::text, ay.name || ' · ' || t.name
		FROM academic_terms t JOIN academic_years ay ON ay.id=t.academic_year_id
		WHERE t.institution_id=$1 ORDER BY t.starts_on DESC, t.sequence`, instID); err == nil {
		for rows.Next() {
			var o option
			if rows.Scan(&o.ID, &o.Name) == nil {
				terms = append(terms, o)
			}
		}
		rows.Close()
	}
	middleware.JSON(w, http.StatusOK, map[string]any{
		"departments": depts, "cohorts": cohorts, "terms": terms,
	})
}

// POST /api/v1/teacher/classes/{classId}/teachers — assigns a co-teacher from the same institute.
func (h *Handler) AddClassTeacher(w http.ResponseWriter, r *http.Request) {
	teacherID := middleware.GetUserID(r)
	instID := middleware.GetInstitutionID(r)
	classID := chi.URLParam(r, "classId")

	var req struct {
		UserID string `json:"user_id"`
	}
	if err := jsonx.NewDecoder(r.Body).Decode(&req); err != nil {
		middleware.BadRequest(w, "invalid request body")
		return
	}
	if _, err := uuid.Parse(req.UserID); err != nil {
		middleware.BadRequest(w, "invalid user_id")
		return
	}

	tx, err := h.db.Begin(r.Context())
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer tx.Rollback(r.Context())

	var ended bool
	err = tx.QueryRow(r.Context(), `SELECT g.archived_at IS NOT NULL FROM groups g
		WHERE g.id=$1 AND g.institution_id=NULLIF($2,'')::uuid AND g.kind='class'
		  AND EXISTS(SELECT 1 FROM group_teachers gt WHERE gt.group_id=g.id AND gt.user_id=$3)
		FOR UPDATE`, classID, instID, teacherID).Scan(&ended)
	if err == pgx.ErrNoRows {
		middleware.NotFound(w, "class")
		return
	}
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if ended {
		middleware.Error(w, http.StatusConflict, "CLASS_ENDED", "Reopen this class before adding co-teachers.")
		return
	}

	var targetID string
	err = tx.QueryRow(r.Context(), `SELECT id::text FROM users
		WHERE id=$1 AND institution_id=$2::uuid AND role='teacher' AND status='active' AND deleted_at IS NULL FOR SHARE`,
		req.UserID, instID).Scan(&targetID)
	if err == pgx.ErrNoRows {
		middleware.BadRequest(w, "Choose an active teacher in this institution.")
		return
	}
	if err != nil {
		middleware.InternalError(w)
		return
	}

	tag, err := tx.Exec(r.Context(), `INSERT INTO group_teachers (group_id, user_id) VALUES ($1,$2) ON CONFLICT DO NOTHING`, classID, targetID)
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if tag.RowsAffected() > 0 {
		if _, err = tx.Exec(r.Context(), `INSERT INTO audit_log (admin_id, admin_name, admin_role, action_type, target_type, target_id, reason, institution_id)
			SELECT id, COALESCE(display_name,''), role, 'add_teacher_to_group', 'group', $2, $3, NULLIF($4,'')::uuid FROM users WHERE id=$1`,
			teacherID, classID, targetID, instID); err != nil {
			middleware.InternalError(w)
			return
		}
	}
	if err = tx.Commit(r.Context()); err != nil {
		middleware.InternalError(w)
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]any{"message": "co-teacher added", "changed": tag.RowsAffected() > 0})
}

// DELETE /api/v1/teacher/classes/{classId}/teachers/{userId} — removes a co-teacher.
func (h *Handler) RemoveClassTeacher(w http.ResponseWriter, r *http.Request) {
	teacherID := middleware.GetUserID(r)
	instID := middleware.GetInstitutionID(r)
	classID := chi.URLParam(r, "classId")
	targetUserID := chi.URLParam(r, "userId")
	if _, err := uuid.Parse(targetUserID); err != nil {
		middleware.BadRequest(w, "invalid user_id")
		return
	}

	tx, err := h.db.Begin(r.Context())
	if err != nil {
		middleware.InternalError(w)
		return
	}
	defer tx.Rollback(r.Context())

	var ok bool
	err = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM groups g
		JOIN group_teachers gt ON gt.group_id=g.id AND gt.user_id=$3
		WHERE g.id=$1 AND g.institution_id=NULLIF($2,'')::uuid AND g.kind='class')`,
		classID, instID, teacherID).Scan(&ok)
	if err != nil || !ok {
		middleware.NotFound(w, "class")
		return
	}

	var count int
	if err = tx.QueryRow(r.Context(), `SELECT COUNT(*) FROM group_teachers WHERE group_id=$1`, classID).Scan(&count); err != nil {
		middleware.InternalError(w)
		return
	}
	var exists bool
	if err = tx.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM group_teachers WHERE group_id=$1 AND user_id=$2)`, classID, targetUserID).Scan(&exists); err != nil {
		middleware.InternalError(w)
		return
	}
	if !exists {
		middleware.NotFound(w, "teacher assignment")
		return
	}
	if count <= 1 {
		middleware.Error(w, http.StatusConflict, "LAST_TEACHER", "A class must have at least one teacher.")
		return
	}

	if _, err = tx.Exec(r.Context(), `DELETE FROM group_teachers WHERE group_id=$1 AND user_id=$2`, classID, targetUserID); err != nil {
		middleware.InternalError(w)
		return
	}
	if _, err = tx.Exec(r.Context(), `INSERT INTO audit_log (admin_id, admin_name, admin_role, action_type, target_type, target_id, reason, institution_id)
		SELECT id, COALESCE(display_name,''), role, 'remove_teacher_from_group', 'group', $2, $3, NULLIF($4,'')::uuid FROM users WHERE id=$1`,
		teacherID, classID, targetUserID, instID); err != nil {
		middleware.InternalError(w)
		return
	}
	if err = tx.Commit(r.Context()); err != nil {
		middleware.InternalError(w)
		return
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "teacher removed"})
}

// POST /api/v1/teacher/classes/{classId}/end — "promote": the class ends,
// members keep it as a past class and rejoin their next one by code.
func (h *Handler) EndClass(w http.ResponseWriter, r *http.Request) {
	classID := chi.URLParam(r, "classId")
	tag, err := h.db.Exec(r.Context(), `UPDATE groups g SET archived_at=now()
		WHERE g.id=$1 AND g.archived_at IS NULL AND g.institution_id=NULLIF($3,'')::uuid
		  AND EXISTS(SELECT 1 FROM group_teachers gt WHERE gt.group_id=g.id AND gt.user_id=$2)`,
		classID, middleware.GetUserID(r), middleware.GetInstitutionID(r))
	if err != nil {
		middleware.InternalError(w)
		return
	}
	if tag.RowsAffected() == 0 {
		middleware.NotFound(w, "class")
		return
	}
	logClassAudit(r, h.db, "archive_group", classID)
	if h.onClassEnded != nil {
		h.onClassEnded(r.Context(), classID)
	}
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "class ended"})
}

// POST /api/v1/teacher/classes/{classId}/reopen — within 90 days of ending.
func (h *Handler) ReopenClass(w http.ResponseWriter, r *http.Request) {
	status, code := qdb.ReopenClass(r.Context(), h.db, chi.URLParam(r, "classId"),
		"institution_id=NULLIF($3,'')::uuid AND EXISTS(SELECT 1 FROM group_teachers gt WHERE gt.group_id=groups.id AND gt.user_id=$2)",
		middleware.GetUserID(r), middleware.GetInstitutionID(r))
	if status != http.StatusOK {
		msg := "This class can't be reopened."
		if code == "DEPARTMENT_ARCHIVED" {
			msg = "Ask your institute to restore this class’s archived department before reopening."
		}
		if code == "CLASS_REOPEN_EXPIRED" {
			msg = "This class ended more than 90 days ago. Create a new class instead."
		}
		middleware.Error(w, status, code, msg)
		return
	}
	logClassAudit(r, h.db, "reopen_group", chi.URLParam(r, "classId"))
	middleware.JSON(w, http.StatusOK, map[string]string{"message": "class reopened"})
}

// logClassAudit writes the same audit rows the institute end/reopen does, so
// the institute's audit log shows which teacher created, edited, ended, or deleted a class. Best-effort.
func logClassAudit(r *http.Request, pool *pgxpool.Pool, action, classID string) {
	pool.Exec(r.Context(), `INSERT INTO audit_log (admin_id, admin_name, admin_role, action_type, target_type, target_id, reason, institution_id)
		SELECT id, COALESCE(display_name,''), role, $2, 'group', $3, '', NULLIF($4,'')::uuid FROM users WHERE id=$1`,
		middleware.GetUserID(r), action, classID, middleware.GetInstitutionID(r))
}
