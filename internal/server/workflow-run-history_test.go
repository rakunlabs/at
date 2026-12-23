package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rakunlabs/ada"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/nativeauth/nativeauthtest"
	"github.com/rakunlabs/at/internal/service"
)

// Background and API runs leave a history row with their outcome; the
// editor's live stream is not recorded (it is watched as it happens).
func TestWorkflowRunHistoryRecordsBackgroundRuns(t *testing.T) {
	f := newMachineFixture(t)
	actor, _ := service.AccessPrincipalFromContext(f.ctx)
	policy, err := f.store.GetExecutionPolicy(f.ctx, f.workspace)
	if err != nil {
		t.Fatal(err)
	}
	policyReq := httptest.NewRequest(http.MethodPut, "/execution-policy", strings.NewReader(`{"mode":"trusted_host","allow_all_nodes":true,"version":`+jsonNumber(policy.Version)+`}`)).WithContext(f.ctx)
	policyReq.SetPathValue("workspace", f.workspace)
	policyW := httptest.NewRecorder()
	f.s.RuntimeExecutionPolicyAPI(policyW, policyReq)
	if policyW.Code != 200 {
		t.Fatalf("configure policy: %d %s", policyW.Code, policyW.Body.String())
	}
	if _, err := f.store.SetAuthUserPassword(t.Context(), actor.UserID, nativeauthtest.PasswordHash, nil); err != nil {
		t.Fatal(err)
	}
	a, err := nativeauth.New(nativeauthtest.Config(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	f.s.nativeAuth = a
	f.s.config.BasePath = "/at"
	f.s.workflowStore, f.s.workflowVersionStore = f.store, f.store
	mux := ada.New()
	a.Register(mux, "/at")
	api := mux.Group("/at/api")
	api.Use(f.s.workspaceBusinessAuthentication())
	api.POST("/v1/workflows", f.s.CreateWorkflowAPI)
	api.POST("/v1/workflows/run/{id}", f.s.RunWorkflowAPI)
	api.POST("/v1/workflows/run-stream/{id}", f.s.RunWorkflowStreamAPI)
	api.GET("/v1/workflows/{id}/runs", f.s.ListWorkflowRunsAPI)
	api.GET("/v1/workflows/{id}/runs/{run}", f.s.GetWorkflowRunAPI)
	api.GET("/v1/workflows/{id}", f.s.GetWorkflowAPI)
	api.PUT("/v1/workflows/{id}", f.s.UpdateWorkflowAPI)
	api.PUT("/v1/workflows/{id}/active-version", f.s.SetActiveVersionAPI)
	cookie := nativeauthtest.LoginCookie(t, mux, "machine-admin")
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/at/api/v1"+path, strings.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("Origin", a.Origin())
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-AT-Workspace-ID", f.workspace)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	create := func(graph string) string {
		t.Helper()
		w := call(http.MethodPost, "/workflows", `{"name":"history-`+time.Now().Format("150405.000000")+`","graph":`+graph+`}`)
		var created service.Workflow
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
			t.Fatalf("create workflow: %d %s", w.Code, w.Body.String())
		}
		return created.ID
	}
	listRuns := func(id string) []service.WorkflowRun {
		t.Helper()
		w := call(http.MethodGet, "/workflows/"+id+"/runs", "")
		var body struct {
			Data []service.WorkflowRun `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatalf("list runs: %d %s", w.Code, w.Body.String())
		}
		return body.Data
	}
	// waitTerminal polls because async runs finish on their own goroutine.
	waitTerminal := func(id string) service.WorkflowRun {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if runs := listRuns(id); len(runs) == 1 && runs[0].Status != service.WorkflowRunRunning {
				return runs[0]
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("run never finished: %+v", listRuns(id))
		return service.WorkflowRun{}
	}

	okGraph := `{"nodes":[{"id":"in","type":"input"},{"id":"out","type":"output"}],"edges":[{"source":"in","source_handle":"data","target":"out","target_handle":"input"}]}`
	failGraph := `{"nodes":[{"id":"in","type":"input"},{"id":"boom","type":"script","data":{"code":"return 1"}},{"id":"cond","type":"conditional","data":{"expression":"undefinedFunction()"}}],"edges":[{"source":"in","source_handle":"data","target":"boom","target_handle":"data"},{"source":"boom","source_handle":"always","target":"cond","target_handle":"data"}]}`

	t.Run("async success", func(t *testing.T) {
		id := create(okGraph)
		if w := call(http.MethodPost, "/workflows/run/"+id, `{"inputs":{"x":1}}`); w.Code != http.StatusAccepted {
			t.Fatalf("run: %d %s", w.Code, w.Body.String())
		}
		run := waitTerminal(id)
		if run.Status != service.WorkflowRunCompleted || run.Source != "api" || run.OwnerUserID != actor.UserID || run.FinishedAt == nil || run.Error != "" {
			t.Fatalf("run = %+v", run)
		}
	})

	t.Run("async failure names the node", func(t *testing.T) {
		id := create(failGraph)
		if w := call(http.MethodPost, "/workflows/run/"+id, `{"inputs":{}}`); w.Code != http.StatusAccepted {
			t.Fatalf("run: %d %s", w.Code, w.Body.String())
		}
		run := waitTerminal(id)
		if run.Status != service.WorkflowRunFailed || run.FailedNodeID != "cond" || run.FailedNodeType != "conditional" || !strings.Contains(run.Error, "undefinedFunction") {
			t.Fatalf("run = %+v", run)
		}
	})

	t.Run("editor stream is not recorded", func(t *testing.T) {
		id := create(okGraph)
		w := call(http.MethodPost, "/workflows/run-stream/"+id, `{"inputs":{}}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), `"done"`) {
			t.Fatalf("stream: %d %s", w.Code, w.Body.String())
		}
		if runs := listRuns(id); len(runs) != 0 {
			t.Fatalf("stream run recorded: %+v", runs)
		}
	})

	t.Run("unknown entry step leaves no run behind", func(t *testing.T) {
		id := create(okGraph)
		if w := call(http.MethodPost, "/workflows/run/"+id, `{"entry_node_ids":["nope"]}`); w.Code != http.StatusBadRequest {
			t.Fatalf("run: %d %s", w.Code, w.Body.String())
		}
		f.s.activeRuns.Range(func(_, value any) bool {
			if value.(*activeRun).WorkflowID == id {
				t.Fatal("refused run stays active")
			}
			return true
		})
	})

	t.Run("details keep content only while bodies are captured", func(t *testing.T) {
		for _, capture := range []bool{true, false} {
			f.s.llmCallStore = f.store
			f.s.llmAudit.enabled.Store(capture)
			f.s.llmAudit.checkedAt.Store(time.Now().Add(time.Hour).UnixNano())
			f.s.llmAudit.inited.Store(true)
			id := create(okGraph)
			if w := call(http.MethodPost, "/workflows/run/"+id, `{"inputs":{"x":"value","password":"hunter2"}}`); w.Code != http.StatusAccepted {
				t.Fatalf("run: %d %s", w.Code, w.Body.String())
			}
			run := waitTerminal(id)
			if run.Steps != nil || run.Data != nil {
				t.Fatalf("list carries details: %+v", run)
			}
			w := call(http.MethodGet, "/workflows/"+id+"/runs/"+run.ID, "")
			var detail service.WorkflowRun
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil {
				t.Fatalf("detail: %d %s", w.Code, w.Body.String())
			}
			if len(detail.Steps) != 2 || detail.Steps[0].NodeID != "in" || len(detail.EntryNodeIDs) != 1 || detail.EntryNodeIDs[0] != "in" {
				t.Fatalf("steps = %+v entries = %v", detail.Steps, detail.EntryNodeIDs)
			}
			if strings.Contains(w.Body.String(), "hunter2") {
				t.Fatal("password kept in history")
			}
			if capture != strings.Contains(w.Body.String(), `"x":"value"`) {
				t.Fatalf("capture=%v body=%s", capture, w.Body.String())
			}
			other := create(okGraph)
			if w := call(http.MethodGet, "/workflows/"+other+"/runs/"+run.ID, ""); w.Code != http.StatusNotFound {
				t.Fatalf("run read through another workflow: %d", w.Code)
			}
		}
		f.s.llmCallStore = nil
	})

	t.Run("saving detects conflicts and publishing keeps the draft", func(t *testing.T) {
		id := create(okGraph)
		get := func() service.Workflow {
			t.Helper()
			var wf service.Workflow
			if w := call(http.MethodGet, "/workflows/"+id, ""); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &wf) != nil {
				t.Fatalf("get: %d %s", w.Code, w.Body.String())
			}
			return wf
		}
		save := func(description, expected string) *httptest.ResponseRecorder {
			return call(http.MethodPut, "/workflows/"+id, `{"name":"wf-`+id+`","description":"`+description+`","graph":`+okGraph+`,"expected_updated_at":"`+expected+`"}`)
		}
		saved := func(w *httptest.ResponseRecorder) service.Workflow {
			t.Helper()
			var wf service.Workflow
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &wf) != nil {
				t.Fatalf("save: %d %s", w.Code, w.Body.String())
			}
			return wf
		}
		opened := get()
		first := saved(save("one", opened.UpdatedAt))
		if first.ActiveVersion == nil || *first.ActiveVersion != 1 || first.UpdatedAt != get().UpdatedAt {
			t.Fatalf("first save = %+v", first)
		}
		if w := save("stale", opened.UpdatedAt); w.Code != http.StatusConflict {
			t.Fatalf("stale save: %d %s", w.Code, w.Body.String())
		}
		if same := saved(save("one", first.UpdatedAt)); *same.LatestVersion != 1 {
			t.Fatalf("unchanged save made version %d", *same.LatestVersion)
		}
		second := saved(save("two", ""))
		if *second.LatestVersion != 2 || *second.ActiveVersion != 1 {
			t.Fatalf("second save = %+v", second)
		}
		if w := call(http.MethodPut, "/workflows/"+id+"/active-version", `{"version":1}`); w.Code != 200 {
			t.Fatalf("activate: %d", w.Code)
		}
		if got := get(); got.Description != "two" || *got.LatestVersion != 2 {
			t.Fatalf("activating an old version replaced the draft: %+v", got)
		}
	})

	t.Run("status filter is validated", func(t *testing.T) {
		id := create(okGraph)
		if w := call(http.MethodGet, "/workflows/"+id+"/runs?status=nope", ""); w.Code != http.StatusBadRequest {
			t.Fatalf("bad status: %d %s", w.Code, w.Body.String())
		}
		if w := call(http.MethodGet, "/workflows/"+id+"/runs?limit=0", ""); w.Code != http.StatusBadRequest {
			t.Fatalf("bad limit: %d %s", w.Code, w.Body.String())
		}
	})
}
