package rule

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/ZerkerEOD/krakenhashes/backend/internal/models"
	"github.com/ZerkerEOD/krakenhashes/backend/internal/urlimport"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// fakeRuleManager is a minimal rule.Manager used to exercise HandleAddRule.
// Only the methods reached by the happy/rejection paths do anything useful; the
// rest satisfy the interface and are not expected to be called.
type fakeRuleManager struct {
	baseDir    string
	addRuleReq *models.RuleAddRequest
}

func (m *fakeRuleManager) GetRulePath(filename string, ruleType string) string {
	return filepath.Join(m.baseDir, filename)
}

func (m *fakeRuleManager) GetRuleByMD5Hash(ctx context.Context, md5Hash string) (*models.Rule, error) {
	return nil, nil
}

func (m *fakeRuleManager) GetRuleByFilename(ctx context.Context, filename string) (*models.Rule, error) {
	return nil, nil
}

func (m *fakeRuleManager) AddRule(ctx context.Context, req *models.RuleAddRequest, userID uuid.UUID) (*models.Rule, error) {
	m.addRuleReq = req
	return &models.Rule{
		ID:        1,
		Name:      req.Name,
		RuleType:  req.RuleType,
		FileName:  req.FileName,
		MD5Hash:   req.MD5Hash,
		FileSize:  req.FileSize,
		RuleCount: req.RuleCount,
	}, nil
}

func (m *fakeRuleManager) VerifyRule(ctx context.Context, id int, req *models.RuleVerifyRequest) error {
	return nil
}

// Remaining interface methods — not exercised by these tests.
func (m *fakeRuleManager) ListRules(ctx context.Context, filters map[string]interface{}) ([]*models.Rule, error) {
	return nil, nil
}
func (m *fakeRuleManager) GetRule(ctx context.Context, id int) (*models.Rule, error) { return nil, nil }
func (m *fakeRuleManager) GetRuleByName(ctx context.Context, name string) (*models.Rule, error) {
	return nil, nil
}
func (m *fakeRuleManager) UpdateRule(ctx context.Context, id int, req *models.RuleUpdateRequest, userID uuid.UUID) (*models.Rule, error) {
	return nil, nil
}
func (m *fakeRuleManager) DeleteRule(ctx context.Context, id int, confirmID *int) error { return nil }
func (m *fakeRuleManager) GetDeletionImpact(ctx context.Context, id int) (*models.DeletionImpact, error) {
	return nil, nil
}
func (m *fakeRuleManager) MarkRuleMissing(ctx context.Context, id int) (bool, error) {
	return false, nil
}
func (m *fakeRuleManager) RestoreRuleOnDisk(ctx context.Context, id int) (bool, error) {
	return false, nil
}
func (m *fakeRuleManager) UpdateRuleFileInfo(ctx context.Context, id int, md5Hash string, fileSize int64) error {
	return nil
}
func (m *fakeRuleManager) AddRuleTag(ctx context.Context, id int, tag string, userID uuid.UUID) error {
	return nil
}
func (m *fakeRuleManager) DeleteRuleTag(ctx context.Context, id int, tag string) error { return nil }
func (m *fakeRuleManager) CountRulesInFile(filepath string) (int64, error)             { return 0, nil }
func (m *fakeRuleManager) CalculateFileMD5(filepath string) (string, error)            { return "", nil }

// addRuleRequest builds a multipart upload request for HandleAddRule.
func addRuleRequest(t *testing.T, ruleType, fileName, body string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("name", "test-rule"))
	require.NoError(t, w.WriteField("rule_type", ruleType))
	fw, err := w.CreateFormFile("file", fileName)
	require.NoError(t, err)
	_, err = fw.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	req := httptest.NewRequest(http.MethodPost, "/api/rules/upload", &buf)
	req.Header.Set("Content-Type", w.FormDataContentType())
	req = req.WithContext(context.WithValue(req.Context(), "user_id", uuid.NewString()))
	return req
}

// TestHandleAddRule_JohnRejectsSectionHeader: a John rule file containing a
// [section] header is rejected with 400 and never reaches the database.
func TestHandleAddRule_JohnRejectsSectionHeader(t *testing.T) {
	m := &fakeRuleManager{baseDir: t.TempDir()}
	h := NewHandler(m, nil, urlimport.NewRegistry())

	req := addRuleRequest(t, "john", "bad.rule", "[List.Rules:Wordlist]\nc\nu\n")
	rr := httptest.NewRecorder()
	h.HandleAddRule(rr, req)

	require.Equal(t, http.StatusBadRequest, rr.Code)
	require.Contains(t, rr.Body.String(), "section")
	require.Nil(t, m.addRuleReq, "rejected upload must not create a rule")
}

// TestHandleAddRule_JohnAcceptedAndCounted: a John rule file with no [section]
// header is accepted and counted with the John-aware (non-empty, non-comment)
// counter — blank lines and # comments are NOT counted.
func TestHandleAddRule_JohnAcceptedAndCounted(t *testing.T) {
	m := &fakeRuleManager{baseDir: t.TempDir()}
	h := NewHandler(m, nil, urlimport.NewRegistry())

	// 5 lines: "c", blank, "# comment", "u", "l" -> John counts c,u,l = 3
	req := addRuleRequest(t, "john", "good.rule", "c\n\n# comment\nu\nl\n")
	rr := httptest.NewRecorder()
	h.HandleAddRule(rr, req)

	require.Equal(t, http.StatusCreated, rr.Code, "body: %s", rr.Body.String())
	require.NotNil(t, m.addRuleReq)
	require.Equal(t, "john", m.addRuleReq.RuleType)
	require.Equal(t, int64(3), m.addRuleReq.RuleCount, "John counter skips blank + comment lines")
}

// TestHandleAddRule_HashcatUnchanged: a hashcat upload is unchanged — blank
// lines are counted as passthrough rules, and a bracketed line is counted like
// any other rule (the [section] check never runs for hashcat).
func TestHandleAddRule_HashcatUnchanged(t *testing.T) {
	m := &fakeRuleManager{baseDir: t.TempDir()}
	h := NewHandler(m, nil, urlimport.NewRegistry())

	// Non-# lines (hashcat counts blank lines too): "c", blank, "[List.Rules:Wordlist]", "u" = 4
	req := addRuleRequest(t, "hashcat", "hc.rule", "c\n\n# comment\n[List.Rules:Wordlist]\nu\n")
	rr := httptest.NewRecorder()
	h.HandleAddRule(rr, req)

	require.Equal(t, http.StatusCreated, rr.Code, "body: %s", rr.Body.String())
	require.NotNil(t, m.addRuleReq)
	require.Equal(t, "hashcat", m.addRuleReq.RuleType)
	require.Equal(t, int64(4), m.addRuleReq.RuleCount, "hashcat counts blank + bracket lines, skips only # comments")
}

// TestHandleAddRule_HashcatEmptyTypeStillBracketAllowed documents that the
// [section] rejection is John-only: an explicit hashcat upload with a bracket
// line is accepted (empty rule_type is rejected earlier by the existing
// "Rule type is required" check, so it is not exercised here).
func TestHandleAddRule_HashcatBracketAllowed(t *testing.T) {
	m := &fakeRuleManager{baseDir: t.TempDir()}
	h := NewHandler(m, nil, urlimport.NewRegistry())

	req := addRuleRequest(t, "hashcat", "hc2.rule", "[anything]\n")
	rr := httptest.NewRecorder()
	h.HandleAddRule(rr, req)

	require.Equal(t, http.StatusCreated, rr.Code, "body: %s", rr.Body.String())
	require.NotNil(t, m.addRuleReq)
	require.Equal(t, int64(1), m.addRuleReq.RuleCount)
}
