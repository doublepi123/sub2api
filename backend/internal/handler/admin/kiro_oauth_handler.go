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
	Email      string `json:"email"`
	StartURL   string `json:"start_url"`
}

type KiroExchangeCodeRequest struct {
	SessionID        string `json:"session_id" binding:"required"`
	Code             string `json:"code"`
	State            string `json:"state"`
	CallbackURL      string `json:"callback_url"`
	CallbackURLCamel string `json:"callbackUrl"`
	ProxyID          *int64 `json:"proxy_id"`
}

// GenerateAuthURL registers a Builder ID client or builds a portal login URL.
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
	result, err := h.kiroOAuthService.GenerateAuthURLWithOptions(c.Request.Context(), &service.KiroOAuthStartOptions{
		ProxyID:    req.ProxyID,
		Region:     req.Region,
		AuthMethod: req.AuthMethod,
		Email:      req.Email,
		StartURL:   req.StartURL,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

// ExchangeCode trades the pasted callback URL (or legacy code) for Kiro
// credentials. Organization leg 1 returns an authorization_url and keeps the
// same session_id; leg 2 completes the token exchange.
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
	callbackURL := req.CallbackURL
	if callbackURL == "" {
		callbackURL = req.CallbackURLCamel
	}
	result, err := h.kiroOAuthService.ExchangeCode(c.Request.Context(), &service.KiroOAuthExchangeInput{
		SessionID:   req.SessionID,
		Code:        req.Code,
		State:       req.State,
		CallbackURL: callbackURL,
		ProxyID:     req.ProxyID,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}
