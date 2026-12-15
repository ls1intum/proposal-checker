package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/limits"
	"github.com/ls1intum/proposal-checker/server/internal/llm"
	"github.com/ls1intum/proposal-checker/server/internal/metrics"
	"github.com/ls1intum/proposal-checker/server/internal/pdf"
	"github.com/ls1intum/proposal-checker/server/internal/pipeline"
	"github.com/ls1intum/proposal-checker/server/internal/sessions"
)

// sanitizeError mirrors the former sanitizeError for string errors.
func sanitizeError(msg string) string {
	if len([]rune(msg)) > 200 || strings.Contains(msg, "Error:") || strings.Contains(msg, "at ") {
		return "Review processing failed"
	}
	return msg
}

// runSpec describes one pipeline run.
type runSpec struct {
	ID         string
	Retry      int
	Meta       db.ReviewMeta
	Model      *llm.Model
	Mode       string
	Groups     []string // nil = all mode groups
	PDF        []byte
	PrevReview *db.ReviewRow // previous version (revision review)
}

// startRun launches the pipeline in the background and wires its events to the
// session store and the database (shared by upload, retry and new version).
// It returns false without starting anything when the session was cancelled
// or removed (account erasure) since it was created.
func (s *Server) startRun(spec runSpec) bool {
	ctx, cancel := context.WithCancel(s.BG)
	if !s.Sessions.SetCancel(spec.ID, spec.Retry, cancel) {
		cancel()
		return false
	}
	retry := spec.Retry
	send := func(event string, data any) { s.Sessions.Emit(spec.ID, event, data, retry) }
	var mu sync.Mutex
	last := map[string]time.Time{}
	throttled := func(key, event string, data any) {
		mu.Lock()
		now := time.Now()
		if now.Sub(last[key]) < 200*time.Millisecond {
			mu.Unlock()
			return
		}
		last[key] = now
		mu.Unlock()
		send(event, data)
	}
	usageFields := func(group string, n int, u *llm.Usage) map[string]any {
		m := map[string]any{"groupId": group, "findingCount": n}
		if u != nil {
			m["inputTokens"], m["outputTokens"], m["reasoningTokens"] = u.InputTokens, u.OutputTokens, u.ReasoningTokens
		}
		return m
	}
	maxPages := s.Cfg.MaxPagesProp
	if spec.Mode == "thesis" {
		maxPages = s.Cfg.MaxPagesThesis
	}
	opts := pipeline.Options{Model: spec.Model, Mode: spec.Mode, SelectedGroups: spec.Groups, MaxPages: maxPages}
	if p := spec.PrevReview; p != nil {
		var fb struct {
			Findings []llm.Finding `json:"findings"`
			Summary  string        `json:"summary"`
		}
		if json.Unmarshal(p.Feedback, &fb) == nil && fb.Findings != nil {
			opts.PrevFindings, opts.PrevAssessment, opts.PrevReviewID = fb.Findings, fb.Summary, p.ID
			actx, acancel := context.WithTimeout(s.BG, 10*time.Second)
			adj, err := s.DB.GetAdjudicationsForReview(actx, p.ID)
			acancel()
			if err != nil {
				slog.Error("failed to load adjudications", "error", err)
			}
			if len(fb.Findings) > 0 && adj != nil {
				opts.PrevAdjudicated = map[int]*llm.Adjudication{}
				for k, a := range adj {
					opts.PrevAdjudicated[k] = &llm.Adjudication{AnnotationStatus: a.AnnotationStatus, OverriddenSeverity: a.OverriddenSeverity, HasComments: a.HasComments}
				}
			}
		}
	}
	bg := context.WithoutCancel(s.BG)
	cb := pipeline.Callbacks{
		OnStep:        func(step, status string) { send("step", map[string]any{"step": step, "status": status}) },
		OnCheckStart:  func(g string) { send("check-start", map[string]any{"groupId": g}) },
		OnCheckDone:   func(g string, n int, u *llm.Usage) { send("check-complete", usageFields(g, n, u)) },
		OnCheckFailed: func(g, e string) { send("check-failed", map[string]any{"groupId": g, "error": e}) },
		OnCheckTokens: func(g string, n int, p llm.Phase) {
			throttled("check:"+g, "check-tokens", map[string]any{"groupId": g, "tokens": n, "phase": p})
		},
		OnCheckThink: func(g, t string) {
			throttled("check-thinking:"+g, "check-thinking", map[string]any{"groupId": g, "text": t})
		},
		OnMergeTokens: func(n int, p llm.Phase) { throttled("merge", "merge-tokens", map[string]any{"tokens": n, "phase": p}) },
		OnMergeThink:  func(t string) { throttled("merge-thinking", "merge-thinking", map[string]any{"text": t}) },
		OnMergeUsage: func(u llm.Usage) {
			send("merge-usage", map[string]any{"inputTokens": u.InputTokens, "outputTokens": u.OutputTokens, "reasoningTokens": u.ReasoningTokens})
		},
		OnInputTokens: func(n int) { send("input-estimate", map[string]any{"tokens": n}) },
		OnPerformance: func(g string, d time.Duration, u *llm.Usage, status string) {
			p := db.CheckPerformance{ReviewID: spec.ID, CheckGroup: g, DurationMs: int(d.Milliseconds()), Status: status}
			if u != nil {
				p.PromptTokens, p.CompletionTokens, p.ReasoningTokens = u.InputTokens, u.OutputTokens, u.ReasoningTokens
			}
			// A stalled database must not block the check worker (and the pipeline timeout).
			pctx, pcancel := context.WithTimeout(bg, 10*time.Second)
			defer pcancel()
			if err := s.DB.InsertCheckPerformance(pctx, p); err != nil {
				slog.Error("failed to record check metrics", "group", g, "error", err)
			}
		},
		OnResult: func(fb *llm.MergedFeedback) {
			// Only the winner of the final transition writes (a cancel or an
			// account erasure may have won). The browser learns the outcome only
			// after it is saved.
			if !s.Sessions.Reserve(spec.ID, retry) {
				return
			}
			wctx, wcancel := context.WithTimeout(bg, 30*time.Second)
			defer wcancel()
			if err := s.DB.CompleteReview(wctx, spec.ID, fb, spec.Meta, retry); err != nil {
				msg := "The review could not be saved. Please retry it."
				if errors.Is(err, db.ErrNotCurrent) {
					msg = "The review was changed or deleted while it ran. Its result was not saved."
				} else {
					slog.Error("DB complete failed", "review", spec.ID, "error", err)
				}
				metrics.ReviewsFinished.WithLabelValues("error").Inc()
				s.Sessions.Publish(spec.ID, "error", sessions.NamedEvent{Name: "error", Data: map[string]any{"error": msg}})
				return
			}
			metrics.ReviewsFinished.WithLabelValues("done").Inc()
			s.Sessions.Publish(spec.ID, "done",
				sessions.NamedEvent{Name: "result", Data: map[string]any{"feedback": fb}},
				sessions.NamedEvent{Name: "done", Data: map[string]any{}})
			prev, err := s.DB.GetPreviousVersionReviewID(wctx, spec.ID)
			if err == nil && prev != nil {
				if _, err := s.DB.GenerateRevisionSummary(wctx, *prev, spec.ID); err != nil {
					slog.Error("revision summary generation failed", "error", err)
				}
			}
		},
		OnError: func(msg string) {
			// The pipeline already logged a log-safe form of the cause; msg may
			// quote model output, so it is not logged here.
			clean := sanitizeError(msg)
			if !s.Sessions.Reserve(spec.ID, retry) {
				return
			}
			metrics.ReviewsFinished.WithLabelValues("error").Inc()
			wctx, wcancel := context.WithTimeout(bg, 30*time.Second)
			defer wcancel()
			if err := s.DB.FailReview(wctx, spec.ID, clean, spec.Meta, retry); err != nil && !errors.Is(err, db.ErrNotCurrent) {
				slog.Error("DB fail failed", "review", spec.ID, "error", err)
			}
			s.Sessions.Publish(spec.ID, "error", sessions.NamedEvent{Name: "error", Data: map[string]any{"error": clean}})
		},
	}
	send("step", map[string]any{"step": "upload", "status": "done"})
	metrics.ReviewsStarted.Inc()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		pipeline.Run(ctx, spec.PDF, opts, cb)
	}()
	return true
}

// sessionMeta rebuilds the review fields of a run from its session.
func sessionMeta(rs *sessions.Session) db.ReviewMeta {
	return db.ReviewMeta{UserID: rs.UserID, UserEmail: rs.UserEmail, UserName: rs.UserName, Provider: rs.Provider, Model: strPtr(rs.Model),
		ReviewMode: rs.Mode, FileName: strPtr(rs.FileName), SupervisorID: strPtr(rs.SupervisorID), StudentID: strPtr(rs.StudentID)}
}

// busy answers 503 when the server runs as many reviews as it can hold.
func busy(c *gin.Context) {
	c.Header("Retry-After", "60")
	jsonErr(c, 503, "Too many reviews are running. Please try again in a few minutes.")
}

func rateLimited(c *gin.Context, l *limits.Sliding, key string) bool {
	ok, retry := l.Allow(key)
	if ok {
		return false
	}
	ra := retry
	if ra == 0 {
		ra = 60
	}
	c.Header("Retry-After", strconv.Itoa(ra))
	writeJSON(c, 429, gin.H{"error": fmt.Sprintf("Rate limit exceeded (%d reviews per %s)", l.Max(), limits.FormatWindow(l.Window())), "retryAfter": retry})
	c.Abort()
	return true
}

// readPDF reads the "file" form field; it writes the error response.
func (s *Server) readPDF(c *gin.Context, form *multipart.Form) (*multipart.FileHeader, []byte, bool) {
	files := form.File["file"]
	if len(files) == 0 {
		jsonErr(c, 400, "No file provided")
		return nil, nil, false
	}
	fh := files[0]
	if fh.Header.Get("Content-Type") != "application/pdf" {
		jsonErr(c, 400, "Only PDF files are accepted")
		return nil, nil, false
	}
	max := int64(s.Cfg.MaxPDFSizeMB) * 1024 * 1024
	if fh.Size > max {
		jsonErr(c, 400, fmt.Sprintf("File too large. Maximum size is %dMB.", s.Cfg.MaxPDFSizeMB))
		return nil, nil, false
	}
	f, err := fh.Open()
	if err != nil {
		jsonErr(c, 400, "No file provided")
		return nil, nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		internal(c, "Failed to read upload", err)
		return nil, nil, false
	}
	return fh, data, true
}

func (s *Server) parseForm(c *gin.Context) (*multipart.Form, bool) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, int64(s.Cfg.MaxPDFSizeMB+2)*1024*1024)
	if err := c.Request.ParseMultipartForm(32 << 20); err != nil {
		jsonErr(c, 400, "Invalid form data")
		return nil, false
	}
	return c.Request.MultipartForm, true
}

func formValue(f *multipart.Form, k string) (string, bool) {
	v, ok := f.Value[k]
	if !ok || len(v) == 0 {
		return "", false
	}
	return v[0], true
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (s *Server) checkProvider(c *gin.Context, role, provider, deniedMsg string) bool {
	allowed, status := s.Access.CanUse(c.Request.Context(), role, provider)
	if status == "unavailable" {
		jsonErr(c, 503, "Provider configuration unavailable")
		return false
	}
	if !allowed {
		jsonErr(c, 403, deniedMsg)
		return false
	}
	return true
}

func providerUnavailable(c *gin.Context, provider string, err error) {
	slog.Error("provider unavailable", "provider", provider, "error", err.Error())
	jsonErr(c, 503, "Selected provider is not configured")
}

// postReview: POST /api/review.
func (s *Server) postReview(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	if sess.User.Role != "admin" && rateLimited(c, s.ReviewLimit, sess.User.ID) {
		return
	}
	form, ok := s.parseForm(c)
	if !ok {
		return
	}
	// The page sends the account it was opened with: an upload from a tab that
	// still shows another account (signed in elsewhere since) is refused.
	if exp, _ := formValue(form, "expectedUserId"); exp != "" && exp != sess.User.ID {
		writeJSON(c, 409, gin.H{"error": "You are now signed in with another account. Reload the page and upload again.", "code": "account_changed"})
		return
	}
	if len(form.File["file"]) == 0 {
		jsonErr(c, 400, "No file provided")
		return
	}
	provider, _ := formValue(form, "provider")
	if !llm.IsProvider(provider) {
		jsonErr(c, 400, "Invalid provider")
		return
	}
	modelRaw, _ := formValue(form, "model")
	mode, _ := formValue(form, "mode")
	if mode != "thesis" {
		mode = "proposal"
	}
	modeGroups := llm.CheckGroups(mode)
	var selected []string
	if raw, ok := formValue(form, "selectedGroups"); ok && raw != "" {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) != nil {
			jsonErr(c, 400, "Invalid selectedGroups format")
			return
		}
		arr, isArr := parsed.([]any)
		if !isArr || len(arr) == 0 {
			jsonErr(c, 400, "selectedGroups must be a non-empty array")
			return
		}
		req := map[string]bool{}
		for _, x := range arr {
			if g, ok := x.(string); ok {
				req[g] = true
			}
		}
		for _, g := range modeGroups {
			if req[g] {
				selected = append(selected, g)
			}
		}
		if len(selected) == 0 {
			jsonErr(c, 400, "No valid check groups selected")
			return
		}
	}
	resolved := selected
	if resolved == nil {
		resolved = modeGroups
	}
	ctx := c.Request.Context()
	var supervisorID, studentID string
	if sess.User.Role == "student" {
		if sup, _ := formValue(form, "supervisorId"); sup != "" {
			u, err := s.DB.GetUserByID(ctx, sup)
			if err != nil || (u.Role != "phd" && u.Role != "admin") {
				jsonErr(c, 400, "Invalid supervisor selection")
				return
			}
			supervisorID, studentID = sup, sess.User.ID
		}
	} else if st, _ := formValue(form, "studentId"); st != "" {
		u, err := s.DB.GetUserByID(ctx, st)
		if err != nil || u.Role != "student" {
			jsonErr(c, 400, "Invalid student selection")
			return
		}
		studentID, supervisorID = st, sess.User.ID
	}
	if !s.checkProvider(c, sess.User.Role, provider, "Your role does not allow this provider") {
		return
	}
	reqModel := ""
	if provider == "cloud" {
		reqModel = modelRaw
	}
	cfg, err := llm.GetProviderConfig(provider, s.Env, sess.User.Role, reqModel)
	if err != nil {
		providerUnavailable(c, provider, err)
		return
	}
	fh, data, ok := s.readPDF(c, form)
	if !ok {
		return
	}
	hash := pdf.Hash(data)
	owner := studentID
	if owner == "" {
		owner = sess.User.ID
	}
	dup, err := s.DB.FindDuplicateReview(ctx, hash, mode, owner, provider, &cfg.Model)
	if err != nil {
		internal(c, "Failed to check duplicates", err)
		return
	}
	if dup != nil && canAccessReview(sess, dup) {
		writeJSON(c, 200, gin.H{"id": dup.ID, "duplicate": true})
		return
	}
	model := cfg.Model
	meta := db.ReviewMeta{UserID: sess.User.ID, UserEmail: sess.User.Email, UserName: sess.User.Name, Provider: provider,
		Model: &model, ReviewMode: mode, FileName: strPtr(fh.Filename), SupervisorID: strPtr(supervisorID), StudentID: strPtr(studentID)}
	id, err := s.Sessions.Create(sessions.Options{UserID: sess.User.ID, UserEmail: sess.User.Email, UserName: sess.User.Name,
		Provider: provider, Model: model, Mode: mode, SelectedGroups: resolved, FileName: fh.Filename,
		SupervisorID: supervisorID, StudentID: studentID})
	if err != nil {
		busy(c)
		return
	}
	slog.Info("review uploaded", "review", id, "kb", float64(len(data))/1024, "provider", provider, "model", model, "mode", mode, "groups", len(resolved))
	var pdfPath *string
	if p, err := s.Uploads.Save(id, data); err != nil {
		slog.Error("PDF save failed (retry will not be available)", "error", err)
	} else {
		pdfPath = &p
	}
	if err := s.DB.InsertReview(ctx, id, meta, pdfPath, resolved, &hash); err != nil {
		// Terminal writes only update an existing row, so a run without its
		// row would be lost: stop here.
		s.Sessions.Cancel(id, "Failed to save the review")
		if pdfPath != nil {
			_ = s.Uploads.Delete(*pdfPath)
		}
		if errors.Is(err, db.ErrUserErased) {
			jsonErr(c, 409, "The account of this review's owner or student was deleted")
			return
		}
		internal(c, "Failed to save the review", err)
		return
	}
	audit(s, id, sess, "review.created", map[string]any{"provider": provider, "model": model, "mode": mode, "fileName": fh.Filename, "groups": len(resolved)})
	if !s.startRun(runSpec{ID: id, Retry: 0, Meta: meta, Model: llm.NewModel(cfg, s.Env, s.HTTPClient), Mode: mode, Groups: selected, PDF: data}) {
		jsonErr(c, 409, "The review was stopped before it started")
		return
	}
	writeJSON(c, 202, gin.H{"id": id})
}

// retryReview: POST /api/review/:id/retry.
func (s *Server) retryReview(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	r, ok := s.loadReview(c, c.Param("id"))
	if !ok {
		return
	}
	if r == nil || (r.UserID != sess.User.ID && sess.User.Role != "admin") {
		jsonErr(c, 404, "Review not found")
		return
	}
	if !s.checkProvider(c, sess.User.Role, r.Provider, "Your role no longer allows this provider") {
		return
	}
	cfg, err := llm.GetStoredReviewProviderConfig(r.Provider, sess.User.Role, r.Model, s.Env)
	if err != nil {
		providerUnavailable(c, r.Provider, err)
		return
	}
	if sess.User.Role != "admin" && rateLimited(c, s.ReviewLimit, sess.User.ID) {
		return
	}
	if r.PdfPath == nil || *r.PdfPath == "" {
		jsonErr(c, 410, "Source PDF is not available for retry. Please upload again.")
		return
	}
	data, err := s.Uploads.Read(*r.PdfPath)
	if err != nil {
		internal(c, "Failed to read PDF", err)
		return
	}
	if data == nil {
		jsonErr(c, 410, "Source PDF has expired. Please upload again.")
		return
	}
	// The active check, the claim and the session registration run under one
	// lock per review, so overlapping retries cannot both start a worker.
	unlock := s.lockRetry(r.ID)
	defer unlock()
	if s.Sessions.Active(r.ID) {
		jsonErr(c, 409, "This review cannot be retried (it may be running or already completed)")
		return
	}
	ctx := c.Request.Context()
	claimed, err := s.DB.ClaimReviewForRetry(ctx, r.ID, cfg.Model, r.RetryCount)
	if err == db.ErrNotFound {
		jsonErr(c, 409, "This review cannot be retried (it may be running or already completed)")
		return
	}
	if err != nil {
		internal(c, "Failed to claim review", err)
		return
	}
	mode := claimed.ReviewMode
	groups := llm.CheckGroups(mode)
	if sg := claimed.SelectedGroupList(); sg != nil {
		set := map[string]bool{}
		for _, g := range sg {
			set[g] = true
		}
		var f []string
		for _, g := range groups {
			if set[g] {
				f = append(f, g)
			}
		}
		groups = f
	}
	fileName := ""
	if claimed.FileName != nil {
		fileName = *claimed.FileName
	}
	model := cfg.Model
	// Keep the student and supervisor of the review, so erasure and access
	// checks during the run see them.
	opts := sessions.Options{UserID: claimed.UserID, UserEmail: claimed.UserEmail, UserName: claimed.UserName,
		Provider: r.Provider, Model: model, Mode: mode, SelectedGroups: groups, FileName: fileName, RetryCount: claimed.RetryCount}
	if claimed.SupervisorID != nil {
		opts.SupervisorID = *claimed.SupervisorID
	}
	if claimed.StudentID != nil {
		opts.StudentID = *claimed.StudentID
	}
	if err := s.Sessions.CreateWithID(r.ID, opts); err != nil {
		// The row is claimed as running; mark the attempt failed so it can be retried later.
		fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer fcancel()
		_ = s.DB.FailReview(fctx, r.ID, "Too many reviews are running. Please retry later.", db.ReviewMeta{UserID: claimed.UserID,
			SupervisorID: claimed.SupervisorID, StudentID: claimed.StudentID}, claimed.RetryCount)
		busy(c)
		return
	}
	// An account erasure of the owner or student may have begun meanwhile: it
	// marks the user before it deletes, and afterwards removes the sessions of
	// the reviews it deleted, so one of the two checks catches this run.
	if db.IsErased(claimed.UserID) || (claimed.StudentID != nil && db.IsErased(*claimed.StudentID)) {
		s.Sessions.Cancel(r.ID, "Account deleted")
		s.Sessions.Remove(r.ID)
		jsonErr(c, 404, "Review not found")
		return
	}
	meta := db.ReviewMeta{UserID: claimed.UserID, UserEmail: claimed.UserEmail, UserName: claimed.UserName, Provider: r.Provider,
		Model: &model, ReviewMode: mode, FileName: claimed.FileName, SupervisorID: claimed.SupervisorID, StudentID: claimed.StudentID}
	slog.Info("retrying review", "review", r.ID, "attempt", claimed.RetryCount, "provider", r.Provider, "model", model)
	audit(s, r.ID, sess, "review.retried", map[string]any{"retryCount": claimed.RetryCount, "provider": r.Provider, "model": model, "mode": mode})
	var prev *db.ReviewRow
	if pid, err := s.DB.GetPreviousVersionReviewID(ctx, r.ID); err == nil && pid != nil {
		// Only a previous version that every reader of this review may read
		// (versions linked across students must not leak findings).
		if pr, err := s.DB.GetReviewByID(ctx, *pid); err == nil && pr != nil && pr.Status == "done" && hasFeedback(pr) && sameDocument(claimed, pr) {
			prev = pr
		}
	}
	if !s.startRun(runSpec{ID: r.ID, Retry: claimed.RetryCount, Meta: meta, Model: llm.NewModel(cfg, s.Env, s.HTTPClient), Mode: mode,
		Groups: groups, PDF: data, PrevReview: prev}) {
		jsonErr(c, 409, "The review was stopped before it started")
		return
	}
	writeJSON(c, 202, gin.H{"id": r.ID})
}

// postVersion: POST /api/review/:id/version.
func (s *Server) postVersion(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	parentID := c.Param("id")
	if !isUUID(parentID) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	if sess.User.Role != "admin" && rateLimited(c, s.ReviewLimit, sess.User.ID) {
		return
	}
	ctx := c.Request.Context()
	parent, err := s.DB.GetReviewByID(ctx, parentID)
	if err != nil {
		internal(c, "Failed to load review", err)
		return
	}
	if parent == nil || !canAccessReview(sess, parent) {
		jsonErr(c, 404, "Review not found")
		return
	}
	if parent.Status != "done" {
		jsonErr(c, 409, "Parent review must be completed before uploading a new version")
		return
	}
	// The new version must belong to the same person as the parent. Without an
	// assigned student it would belong to the uploader, so only the parent's
	// uploader may add it (an admin would otherwise take over the document).
	if (parent.StudentID == nil || *parent.StudentID == "") && sess.User.ID != parent.UserID {
		jsonErr(c, 403, "Only the uploader can add a new version of an unassigned review")
		return
	}
	if g, err := s.DB.GetVersionGroup(ctx, parentID); err != nil {
		internal(c, "Failed to load versions", err)
		return
	} else if g != nil {
		latest := g.Versions[len(g.Versions)-1]
		if latest.ReviewID != parentID {
			if lr, _ := s.DB.GetReviewByID(ctx, latest.ReviewID); lr != nil && lr.Status == "error" {
				jsonErr(c, 409, "The latest version has an error. Please retry it before uploading a new version.")
				return
			}
			jsonErr(c, 409, "You can only upload a new version from the latest version")
			return
		}
	}
	form, ok := s.parseForm(c)
	if !ok {
		return
	}
	if exp, _ := formValue(form, "expectedUserId"); exp != "" && exp != sess.User.ID {
		writeJSON(c, 409, gin.H{"error": "You are now signed in with another account. Reload the page and upload again.", "code": "account_changed"})
		return
	}
	fh, data, ok := s.readPDF(c, form)
	if !ok {
		return
	}
	providerRaw, _ := formValue(form, "provider")
	if providerRaw != "" && !llm.IsProvider(providerRaw) {
		jsonErr(c, 400, "Invalid provider")
		return
	}
	provider := parent.Provider
	if llm.IsProvider(providerRaw) {
		provider = providerRaw
	}
	if !s.checkProvider(c, sess.User.Role, provider, "Your role does not allow this provider") {
		return
	}
	var cfg *llm.ProviderConfig
	if provider == parent.Provider {
		cfg, err = llm.GetStoredReviewProviderConfig(provider, sess.User.Role, parent.Model, s.Env)
	} else {
		cfg, err = llm.GetProviderConfig(provider, s.Env, sess.User.Role, "")
	}
	if err != nil {
		providerUnavailable(c, provider, err)
		return
	}
	hash := pdf.Hash(data)
	owner := parent.UserID
	if parent.StudentID != nil {
		owner = *parent.StudentID
	}
	model := cfg.Model
	dup, err := s.DB.FindDuplicateReview(ctx, hash, parent.ReviewMode, owner, provider, &model)
	if err != nil {
		internal(c, "Failed to check duplicates", err)
		return
	}
	if dup != nil && dup.ID != parentID && canAccessReview(sess, dup) {
		writeJSON(c, 200, gin.H{"id": dup.ID, "duplicate": true})
		return
	}
	mode := parent.ReviewMode
	groups := llm.CheckGroups(mode)
	if sg := parent.SelectedGroupList(); sg != nil {
		set := map[string]bool{}
		for _, g := range sg {
			set[g] = true
		}
		var f []string
		for _, g := range groups {
			if set[g] {
				f = append(f, g)
			}
		}
		groups = f
	}
	meta := db.ReviewMeta{UserID: sess.User.ID, UserEmail: sess.User.Email, UserName: sess.User.Name, Provider: provider,
		Model: &model, ReviewMode: mode, FileName: strPtr(fh.Filename), SupervisorID: parent.SupervisorID, StudentID: parent.StudentID}
	opts := sessions.Options{UserID: sess.User.ID, UserEmail: sess.User.Email, UserName: sess.User.Name, Provider: provider, Model: model,
		Mode: mode, SelectedGroups: groups, FileName: fh.Filename}
	if parent.SupervisorID != nil {
		opts.SupervisorID = *parent.SupervisorID
	}
	if parent.StudentID != nil {
		opts.StudentID = *parent.StudentID
	}
	id, err := s.Sessions.Create(opts)
	if err != nil {
		busy(c)
		return
	}
	p, err := s.Uploads.Save(id, data)
	if err != nil {
		s.Sessions.Cancel(id, "Failed to save uploaded file")
		slog.Error("PDF save failed", "error", err)
		jsonErr(c, 500, "Failed to save uploaded file")
		return
	}
	if _, _, err := s.DB.CreateVersionedReview(ctx, parentID, id, meta, &p, groups, &hash); err != nil {
		_ = s.Uploads.Delete(p)
		slog.Error("createVersionedReview failed", "error", err)
		msg := "Failed to create version"
		switch err {
		case db.ErrParentNotFound, db.ErrParentNotDone, db.ErrParentNotLatest, db.ErrUserErased:
			msg = err.Error()
		}
		s.Sessions.Cancel(id, msg)
		jsonErr(c, 409, msg)
		return
	}
	audit(s, id, sess, "review.version_created", map[string]any{"parentReviewId": parentID, "provider": provider, "model": model, "mode": mode, "fileName": fh.Filename})
	if !s.startRun(runSpec{ID: id, Retry: 0, Meta: meta, Model: llm.NewModel(cfg, s.Env, s.HTTPClient), Mode: mode, Groups: groups, PDF: data, PrevReview: parent}) {
		jsonErr(c, 409, "The review was stopped before it started")
		return
	}
	writeJSON(c, 202, gin.H{"id": id})
}

// cancelReview: POST /api/review/:id/cancel.
func (s *Server) cancelReview(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	id := c.Param("id")
	if !isUUID(id) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	rs := s.Sessions.Get(id)
	if rs == nil {
		jsonErr(c, 404, "Review not found or already finished")
		return
	}
	if sess.User.Role != "admin" && rs.UserID != sess.User.ID {
		jsonErr(c, 403, "Forbidden")
		return
	}
	if !s.Sessions.Reserve(id, rs.RetryCount) {
		jsonErr(c, 409, "Review already finished")
		return
	}
	s.Sessions.Abort(id)
	meta := sessionMeta(rs)
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 15*time.Second)
	defer fcancel()
	err := s.DB.FailReview(fctx, id, "Cancelled by user", meta, rs.RetryCount)
	s.Sessions.Publish(id, "error", sessions.NamedEvent{Name: "error", Data: map[string]any{"error": "Cancelled by user"}})
	if err != nil && !errors.Is(err, db.ErrNotCurrent) {
		internal(c, "The review was stopped, but its status could not be saved", err)
		return
	}
	audit(s, id, sess, "review.cancelled", map[string]any{})
	writeJSON(c, 200, gin.H{"ok": true})
}

// stream: GET /api/review/:id/stream (SSE with replay).
func (s *Server) stream(c *gin.Context) {
	sess, ok := s.requireAuth(c)
	if !ok {
		return
	}
	id := c.Param("id")
	if !isUUID(id) {
		jsonErr(c, 400, "Invalid review ID")
		return
	}
	rs := s.Sessions.Get(id)
	uid := sess.User.ID
	if rs == nil || !(rs.UserID == uid || rs.StudentID == uid || rs.SupervisorID == uid || sess.User.Role == "admin") {
		jsonErr(c, 404, "Review not found")
		return
	}
	// The stored review decides too: a deleted review, or one this user may no
	// longer read, is not replayed from memory.
	r, err := s.DB.GetReviewByID(c.Request.Context(), id)
	if err != nil {
		internal(c, "Failed to load review", err)
		return
	}
	if r == nil || !canAccessReview(sess, r) {
		jsonErr(c, 404, "Review not found")
		return
	}
	info, replay, sub, running, ok := s.Sessions.Subscribe(id)
	if !ok {
		jsonErr(c, 404, "Review not found")
		return
	}
	defer s.Sessions.Unsubscribe(id, sub)
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.Status(200)
	w := c.Writer
	write := func(event string, data []byte) bool {
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		w.Flush()
		return true
	}
	infoJSON, _ := json.Marshal(info)
	if !write("_session-info", infoJSON) {
		return
	}
	for _, e := range replay {
		if !write(e.Name, e.Data) {
			return
		}
		if e.Name == "done" || e.Name == "error" {
			return
		}
	}
	if !running {
		return
	}
	ctx := c.Request.Context()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	events := make(chan []sessions.Event)
	go func() {
		for {
			batch := sub.Next(ctx)
			if batch == nil {
				close(events)
				return
			}
			select {
			case events <- batch:
			case <-ctx.Done():
				close(events)
				return
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			w.Flush()
		case batch, open := <-events:
			if !open {
				return
			}
			for _, e := range batch {
				if !write(e.Name, e.Data) {
					return
				}
				if e.Name == "done" || e.Name == "error" {
					return
				}
			}
		}
	}
}

// preflight: POST /api/preflight.
func (s *Server) preflight(c *gin.Context) {
	if _, ok := s.requireAuth(c); !ok {
		return
	}
	form, ok := s.parseForm(c)
	if !ok {
		return
	}
	mode, _ := formValue(form, "mode")
	if mode != "thesis" {
		mode = "proposal"
	}
	_, data, ok := s.readPDF(c, form)
	if !ok {
		return
	}
	ex, err := pdf.Extract(c.Request.Context(), data)
	if err != nil {
		slog.Error("preflight extraction failed", "error", err)
		jsonErr(c, 422, "Failed to analyze PDF. The file may be corrupted or password-protected.")
		return
	}
	writeJSON(c, 200, gin.H{"warnings": pdf.Preflight(ex.FullText, ex.PageCount, mode), "pageCount": ex.PageCount})
}
