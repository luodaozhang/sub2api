package admin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/codexsessionroute"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type codexStrictGroupAdminStub struct {
	*stubAdminService
	nextID     int64
	groupsByID map[int64]service.Group
	orderedIDs []int64
}

func newCodexStrictGroupAdminStub() *codexStrictGroupAdminStub {
	return &codexStrictGroupAdminStub{
		stubAdminService: newStubAdminService(),
		nextID:           100,
		groupsByID:       make(map[int64]service.Group),
	}
}

func (s *codexStrictGroupAdminStub) CreateGroup(_ context.Context, input *service.CreateGroupInput) (*service.Group, error) {
	s.nextID++
	platform := service.NormalizeGroupPlatform(input.Platform)
	g := service.Group{
		ID:       s.nextID,
		Name:     input.Name,
		Platform: platform,
		Status:   service.StatusActive,
	}
	s.groupsByID[g.ID] = g
	s.orderedIDs = append(s.orderedIDs, g.ID)
	return &g, nil
}

func (s *codexStrictGroupAdminStub) GetGroup(_ context.Context, id int64) (*service.Group, error) {
	g, ok := s.groupsByID[id]
	if !ok {
		return nil, service.ErrGroupNotFound
	}
	return &g, nil
}

func (s *codexStrictGroupAdminStub) ListGroups(_ context.Context, _, _ int, _, _, _ string, _ *bool, _, _ string) ([]service.Group, int64, error) {
	out := make([]service.Group, 0, len(s.orderedIDs))
	for _, id := range s.orderedIDs {
		if g, ok := s.groupsByID[id]; ok {
			out = append(out, g)
		}
	}
	return out, int64(len(out)), nil
}

func (s *codexStrictGroupAdminStub) GetAllGroups(_ context.Context) ([]service.Group, error) {
	out, _, err := s.ListGroups(context.Background(), 1, 100, "", "", "", nil, "", "")
	return out, err
}

func (s *codexStrictGroupAdminStub) UpdateGroup(_ context.Context, id int64, input *service.UpdateGroupInput) (*service.Group, error) {
	g, ok := s.groupsByID[id]
	if !ok {
		return nil, service.ErrGroupNotFound
	}
	if input.Name != "" {
		g.Name = input.Name
	}
	if input.Platform != "" {
		g.Platform = input.Platform
	}
	s.groupsByID[id] = g
	return &g, nil
}

func (s *codexStrictGroupAdminStub) DuplicateGroup(_ context.Context, id int64, _, _ string) (*service.Group, error) {
	src, ok := s.groupsByID[id]
	if !ok {
		return nil, service.ErrGroupNotFound
	}
	s.nextID++
	dup := src
	dup.ID = s.nextID
	dup.Name = src.Name + " Copy"
	dup.Status = "inactive"
	s.groupsByID[dup.ID] = dup
	s.orderedIDs = append(s.orderedIDs, dup.ID)
	return &dup, nil
}

func (s *codexStrictGroupAdminStub) DeleteGroup(_ context.Context, id int64) error {
	delete(s.groupsByID, id)
	return nil
}

func newStandardGroupRouter(svc service.AdminService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := NewGroupHandlerWithConfig(svc, nil, nil, &config.Config{RunMode: config.RunModeStandard})
	r := gin.New()
	r.GET("/groups", h.List)
	r.GET("/groups/all", h.GetAll)
	r.GET("/groups/:id", h.GetByID)
	r.POST("/groups", h.Create)
	r.PUT("/groups/:id", h.Update)
	r.POST("/groups/:id/duplicate", h.Duplicate)
	r.DELETE("/groups/:id", h.Delete)
	return r
}

func TestGroupHandlerCodexStrictSessionRoutingCRUD(t *testing.T) {
	mem := codexsessionroute.NewMemoryStore(24*time.Hour, nil)
	restore := codexsessionroute.SetStoreForTest(mem)
	defer restore()

	svc := newCodexStrictGroupAdminStub()
	r := newStandardGroupRouter(svc)

	// 1. Create OpenAI group with strict routing enabled.
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/groups", bytes.NewBufferString(`{"name":"codex-strict","platform":"openai","codex_strict_session_routing_enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	strictID := gjson.GetBytes(res.Body.Bytes(), "data.id").Int()
	require.Positive(t, strictID)
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())

	// 2. Create non-OpenAI group with strict=true: ignored and forced false.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/groups", bytes.NewBufferString(`{"name":"claude-normal","platform":"anthropic","codex_strict_session_routing_enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	anthropicID := gjson.GetBytes(res.Body.Bytes(), "data.id").Int()
	require.False(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())

	// 3. GetByID, List, and GetAll all hydrate the persisted flag accurately.
	res = httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/groups/101", nil))
	require.Equal(t, http.StatusOK, res.Code)
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())

	res = httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/groups", nil))
	require.Equal(t, http.StatusOK, res.Code)
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.items.0.codex_strict_session_routing_enabled").Bool())
	require.False(t, gjson.GetBytes(res.Body.Bytes(), "data.items.1.codex_strict_session_routing_enabled").Bool())

	res = httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/groups/all", nil))
	require.Equal(t, http.StatusOK, res.Code)
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.0.codex_strict_session_routing_enabled").Bool())
	require.False(t, gjson.GetBytes(res.Body.Bytes(), "data.1.codex_strict_session_routing_enabled").Bool())

	// 4. Partial Update omitting codex_strict_session_routing_enabled preserves true.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/groups/101", bytes.NewBufferString(`{"name":"codex-strict-renamed"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())

	// 5. Duplicate copies strict routing policy to the cloned group.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/groups/101/duplicate", nil)
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	dupID := gjson.GetBytes(res.Body.Bytes(), "data.id").Int()
	require.Positive(t, dupID)
	require.True(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())
	dupPersisted, err := mem.GetGroupStrictRouting(context.Background(), dupID)
	require.NoError(t, err)
	require.True(t, dupPersisted)

	// 6. Explicit Update to false disables policy.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/groups/101", bytes.NewBufferString(`{"codex_strict_session_routing_enabled":false}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	require.False(t, gjson.GetBytes(res.Body.Bytes(), "data.codex_strict_session_routing_enabled").Bool())
	persistedAfterOff, err := mem.GetGroupStrictRouting(context.Background(), strictID)
	require.NoError(t, err)
	require.False(t, persistedAfterOff)

	// 7. Delete cleans up stored group policy row.
	res = httptest.NewRecorder()
	r.ServeHTTP(res, httptest.NewRequest(http.MethodDelete, "/groups/103", nil))
	require.Equal(t, http.StatusOK, res.Code)
	dupAfterDelete, err := mem.GetGroupStrictRouting(context.Background(), dupID)
	require.NoError(t, err)
	require.False(t, dupAfterDelete)
	require.NotEqual(t, anthropicID, strictID)
}

func TestGroupHandlerCodexStrictFailsLoudlyWhenStoreUnavailable(t *testing.T) {
	restore := codexsessionroute.SetStoreForTest(nil)
	defer restore()

	svc := newCodexStrictGroupAdminStub()
	r := newStandardGroupRouter(svc)

	// Creating with explicit true fails with 503 before creating an orphan group.
	res := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/groups", bytes.NewBufferString(`{"name":"codex-strict","platform":"openai","codex_strict_session_routing_enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
	require.Empty(t, svc.groupsByID)

	// Creating with default false still succeeds without a store.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/groups", bytes.NewBufferString(`{"name":"codex-normal","platform":"openai"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusOK, res.Code)
	require.Len(t, svc.groupsByID, 1)

	// Updating with explicit true fails with 503 BEFORE mutating other group fields.
	res = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/groups/101", bytes.NewBufferString(`{"name":"renamed-should-not-commit","codex_strict_session_routing_enabled":true}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(res, req)
	require.Equal(t, http.StatusServiceUnavailable, res.Code)
	require.Equal(t, "codex-normal", svc.groupsByID[101].Name)
}
