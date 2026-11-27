package teacher

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
)

func teacherJSONRequest(method, target, body, teacherID, instID string, urlParams map[string]string) *http.Request {
	req := teacherRequest(httptest.NewRequest(method, target, bytes.NewBufferString(body)), teacherID, instID)
	if len(urlParams) > 0 {
		rctx := chi.NewRouteContext()
		for k, v := range urlParams {
			rctx.URLParams.Add(k, v)
		}
		req = req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, rctx))
	}
	return req
}

func TestTeacherCreateUpdateCoTeacherAndDeleteClass(t *testing.T) {
	pool := openTestDB(t)
	f := seedTeacherFixture(t, pool)
	h := NewHandler(pool)
	ctx := context.Background()

	// Create class as TeacherID.
	w := httptest.NewRecorder()
	h.CreateClass(w, teacherJSONRequest("POST", "/classes",
		`{"name":"Physics 101","description":"Mechanics","grade":"11","section":"A"}`,
		f.TeacherID, f.InstitutionID, nil))
	if w.Code != http.StatusCreated {
		t.Fatalf("CreateClass: want 201, got %d body=%s", w.Code, w.Body.String())
	}
	var createdResp struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createdResp); err != nil || createdResp.Data.ID == "" {
		t.Fatalf("decode created class: err=%v body=%s", err, w.Body.String())
	}
	cid := createdResp.Data.ID
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM groups WHERE id=$1`, cid) })

	// Creator should be assigned automatically.
	var assigned int
	pool.QueryRow(ctx, `SELECT count(*) FROM group_teachers WHERE group_id=$1 AND user_id=$2`, cid, f.TeacherID).Scan(&assigned)
	if assigned != 1 {
		t.Fatalf("creator not assigned in group_teachers, count=%d", assigned)
	}

	// Update class details.
	w = httptest.NewRecorder()
	h.UpdateClass(w, teacherJSONRequest("PATCH", "/",
		`{"name":"Physics Honors","grade":"12","section":""}`,
		f.TeacherID, f.InstitutionID, map[string]string{"classId": cid}))
	if w.Code != http.StatusOK {
		t.Fatalf("UpdateClass: want 200, got %d body=%s", w.Code, w.Body.String())
	}
	var name string
	var grade, section *string
	pool.QueryRow(ctx, `SELECT name, grade, section FROM groups WHERE id=$1`, cid).Scan(&name, &grade, &section)
	if name != "Physics Honors" || grade == nil || *grade != "12" || section != nil {
		t.Fatalf("updated class = (%q, %v, %v)", name, grade, section)
	}

	// Add co-teacher LonerTeacherID.
	w = httptest.NewRecorder()
	h.AddClassTeacher(w, teacherJSONRequest("POST", "/",
		`{"user_id":"`+f.LonerTeacherID+`"}`,
		f.TeacherID, f.InstitutionID, map[string]string{"classId": cid}))
	if w.Code != http.StatusOK {
		t.Fatalf("AddClassTeacher: want 200, got %d body=%s", w.Code, w.Body.String())
	}

	// Co-teacher can now edit the class too, and can remove the first teacher.
	w = httptest.NewRecorder()
	h.RemoveClassTeacher(w, teacherJSONRequest("DELETE", "/", "",
		f.LonerTeacherID, f.InstitutionID, map[string]string{"classId": cid, "userId": f.TeacherID}))
	if w.Code != http.StatusOK {
		t.Fatalf("RemoveClassTeacher: want 200, got %d body=%s", w.Code, w.Body.String())
	}

	// Removing the last remaining teacher must be rejected cleanly.
	w = httptest.NewRecorder()
	h.RemoveClassTeacher(w, teacherJSONRequest("DELETE", "/", "",
		f.LonerTeacherID, f.InstitutionID, map[string]string{"classId": cid, "userId": f.LonerTeacherID}))
	if w.Code != http.StatusConflict {
		t.Fatalf("Remove last teacher: want 409, got %d body=%s", w.Code, w.Body.String())
	}

	// Fresh class can be deleted permanently.
	w = httptest.NewRecorder()
	h.DeleteClass(w, teacherJSONRequest("DELETE", "/", "",
		f.LonerTeacherID, f.InstitutionID, map[string]string{"classId": cid}))
	if w.Code != http.StatusOK {
		t.Fatalf("DeleteClass: want 200, got %d body=%s", w.Code, w.Body.String())
	}
	var remaining int
	pool.QueryRow(ctx, `SELECT count(*) FROM groups WHERE id=$1`, cid).Scan(&remaining)
	if remaining != 0 {
		t.Fatalf("expected class deleted, remaining=%d", remaining)
	}
}
