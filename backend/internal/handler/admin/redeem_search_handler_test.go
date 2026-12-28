package admin

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 34 个中文字符是 102 字节：按 100 字节截断会留下半个字符，PostgreSQL 拒绝查询并返回 500。
func TestRedeemSearchKeepsMultibyteCharacters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := newStubAdminService()
	h := NewRedeemHandler(svc, nil)
	router := gin.New()
	router.GET("/redeem-codes", h.List)
	router.GET("/redeem-codes/export", h.Export)

	keyword := strings.Repeat("中", 34)
	for _, path := range []string{"/redeem-codes", "/redeem-codes/export"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?search="+url.QueryEscape(keyword), nil))
		require.Equal(t, http.StatusOK, rec.Code, path)
		require.Equal(t, keyword, svc.lastListRedeemCodes.search, path)
	}
}
