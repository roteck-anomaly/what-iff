package webhook

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"github.com/theimaginaryfoundation/what-iff/internal/middleware"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"go.uber.org/zap"
)

type Handler struct {
	// Only account-key deployments can expose existing connections to a
	// signed owner request. Credential changes require separate owner proof.
	ManageProviders  func(http.ResponseWriter, *http.Request, uuid.UUID, string, uuid.UUID, json.RawMessage)
	ManageChatModels func(http.ResponseWriter, *http.Request, uuid.UUID, uuid.UUID, []string, []uuid.UUID)
	// OutputLimits is wired only by servers with access to the account's connection resolver.
	OutputLimits func(context.Context, uuid.UUID, []*models.Model) map[uuid.UUID]models.ConnectionModelInfo
	provider     Provider
	agent        MessageAgent
	logger       *zap.Logger
}

func NewHandler(provider Provider, agent MessageAgent, logger *zap.Logger) *Handler {
	return &Handler{
		provider: provider,
		agent:    agent,
		logger:   logger,
	}
}

func (h *Handler) RegisterTokenRoutes(router *mux.Router) {
	tokenRouter := router.PathPrefix("/webhook-tokens").Subrouter()
	tokenRouter.HandleFunc("", h.CreateWebhookToken).Methods("POST")
	tokenRouter.HandleFunc("", h.ListWebhookTokens).Methods("GET")
	tokenRouter.HandleFunc("/{id}", h.RevokeWebhookToken).Methods("DELETE")
}

// RegisterWebhookRoutes mounts the webhook surface. The router it is given must already run
// WebhookAuthMiddleware; each route here additionally requires the scope that covers it, so a
// token minted to post messages cannot read, and one minted to read cannot post.
//
// The read routes share names with the session API where one exists (threads, messages, jobs), so
// a client moves between the two by changing the prefix and the credential.
func (h *Handler) RegisterWebhookRoutes(router *mux.Router) {
	write := middleware.RequireWebhookScope(models.WebhookScopeMessagesWrite, h.logger)
	read := middleware.RequireWebhookScope(models.WebhookScopeChatRead, h.logger)
	route := func(path string, scope func(http.Handler) http.Handler, fn http.HandlerFunc, method string) {
		router.Handle(path, scope(fn)).Methods(method)
	}

	route("/chat/{chatId}/messages", write, h.SendChatMessage, http.MethodPost)
	// A bridge can both read and write. Require both token scopes in addition
	// to its independent per-bot signature on the complete request body.
	router.Handle("/chat/{chatId}/discord", read(write(http.HandlerFunc(h.Discord)))).Methods(http.MethodPost)

	route("/chat", read, h.ListChats, http.MethodGet)
	route("/personality", read, h.ListPersonalities, http.MethodGet)
	route("/chat/{chatId}/messages", read, h.ListChatMessages, http.MethodGet)
	route("/chat/{chatId}/summary", read, h.GetChatSummary, http.MethodGet)
	route("/chat/chat-message/{id}", read, h.GetChatMessage, http.MethodGet)
	route("/job/{id}", read, h.GetJob, http.MethodGet)
}
