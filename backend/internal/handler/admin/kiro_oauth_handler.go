package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// KiroOAuthHandler starts and completes AWS Builder ID authorization for Kiro accounts.
type KiroOAuthHandler struct {
	kiroOAuthService *service.KiroOAuthService
}

func NewKiroOAuthHandler(kiroOAuthService *service.KiroOAuthService) *KiroOAuthHandler {
	return &KiroOAuthHandler{kiroOAuthService: kiroOAuthService}
}

type KiroGenerateAuthURLRequest struct {
	ProxyID    *int64 `json:"proxy_id"`
	Region     string `json:"region"`
	AuthMethod string `json:"auth_method"`
}

type KiroExchangeCodeRequest struct {
	SessionID string `json:"session_id" binding:"required"`
	Code      string `json:"code" binding:"required"`
	State     string `json:"state"`
	ProxyID   *int64 `json:"proxy_id"`
}

// GenerateAuthURL registers a Builder ID client and returns the authorize URL.
// POST /api/v1/admin/kiro/oauth/auth-url
func (h *KiroOAuthHandler) GenerateAuthURL(c *gin.Context) {
	if h == nil || h.kiroOAuthService == nil {
		response.InternalError(c, "Kiro OAuth is not configured")
		return
	}
	var req KiroGenerateAuthURLRequest
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			response.BadRequest(c, "Invalid request: "+err.Error())
			return
		}
	}
	result, err := h.kiroOAuthService.GenerateAuthURL(c.Request.Context(), req.ProxyID, req.Region, req.AuthMethod)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

// ExchangeCode trades the pasted callback URL for Builder ID credentials.
// POST /api/v1/admin/kiro/oauth/exchange-code
func (h *KiroOAuthHandler) ExchangeCode(c *gin.Context) {
	if h == nil || h.kiroOAuthService == nil {
		response.InternalError(c, "Kiro OAuth is not configured")
		return
	}
	var req KiroExchangeCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	tokenInfo, err := h.kiroOAuthService.ExchangeCode(c.Request.Context(), &service.KiroOAuthExchangeInput{
		SessionID: req.SessionID,
		Code:      req.Code,
		State:     req.State,
		ProxyID:   req.ProxyID,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, tokenInfo)
}
