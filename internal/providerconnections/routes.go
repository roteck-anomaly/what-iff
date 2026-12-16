package providerconnections

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/gorilla/mux"
	"go.uber.org/zap"

	"github.com/theimaginaryfoundation/what-iff/ent"
	"github.com/theimaginaryfoundation/what-iff/internal/handlers/handlerutils"
	"github.com/theimaginaryfoundation/what-iff/internal/middleware"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"github.com/theimaginaryfoundation/what-iff/internal/reauth"
)

// CustomAddressesAllowed reports whether accounts may choose a provider's
// address: Custom, and the presets for servers on this computer. It is a fact
// the deployment states on GET /provider-access. A deployment that serves the
// public replaces it in an init() to answer false, since reaching an address an
// account typed needs a guard against server-side request forgery that this
// package does not have (ADR 0x027).
var CustomAddressesAllowed = func() bool { return true }

const maxNameLen = 100

// Handler serves the routes an account manages its connections through.
type Handler struct {
	store   *Store
	lister  *Lister
	presets []Preset
	confirm reauth.Confirmer
	logger  *zap.Logger
}

// NewHandler builds the routes over the store, a Lister and the presets the
// deployment offers. confirm checks that whoever adds or redirects a connection
// is the account's owner, not just someone holding its session.
func NewHandler(store *Store, lister *Lister, presets []Preset, confirm reauth.Confirmer, logger *zap.Logger) *Handler {
	return &Handler{store: store, lister: lister, presets: presets, confirm: confirm, logger: logger}
}

// RegisterRoutes mounts the routes on an authenticated router.
func (h *Handler) RegisterRoutes(router *mux.Router) {
	router.HandleFunc("/provider-connections", h.handleList).Methods(http.MethodGet)
	router.HandleFunc("/provider-connections", h.handleCreate).Methods(http.MethodPost)
	router.HandleFunc("/provider-connections/presets", h.handlePresets).Methods(http.MethodGet)
	router.HandleFunc("/provider-connections/{id}", h.handleUpdate).Methods(http.MethodPatch)
	router.HandleFunc("/provider-connections/{id}", h.handleDelete).Methods(http.MethodDelete)
	router.HandleFunc("/provider-connections/{id}/models", h.handleModels).Methods(http.MethodGet)
	router.HandleFunc("/provider-connections/{id}/models", h.handleSetModels).Methods(http.MethodPut)
}

// offered lists the presets this deployment lets accounts use.
func (h *Handler) offered() []Preset {
	allowed := CustomAddressesAllowed()
	out := make([]Preset, 0, len(h.presets))
	for _, p := range h.presets {
		if p.AddressEditable && !allowed {
			continue
		}
		out = append(out, p)
	}
	return out
}

// --- Helpers

func (h *Handler) requireAccount(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	userID, ok := middleware.GetUserIDFromContext(r.Context())
	if !ok {
		handlerutils.RespondWithError(w, h.logger, http.StatusUnauthorized, handlerutils.CodeNotSet, "Unauthorized", nil)
	}
	return userID, ok
}

// confirmOwner answers the request itself and returns false when the owner did
// not confirm.
func (h *Handler) confirmOwner(w http.ResponseWriter, r *http.Request, userID uuid.UUID, password string) bool {
	err := h.confirm.Confirm(r.Context(), userID, password)
	if err == nil {
		return true
	}
	if errors.Is(err, reauth.ErrNotConfirmed) {
		handlerutils.RespondWithError(w, h.logger, http.StatusForbidden, models.ErrCodeReauthenticationRequired,
			"Confirm your current password to change a provider connection", nil)
		return false
	}
	handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to confirm the change", err)
	return false
}

// addressAllowed answers the request itself and returns false when the
// connection's address is the account's choice and this deployment does not
// allow that. It guards every route that reaches such an address, not only
// adding one, so turning the setting off also stops connections already stored.
func (h *Handler) addressAllowed(w http.ResponseWriter, preset Preset) bool {
	if !preset.AddressEditable || CustomAddressesAllowed() {
		return true
	}
	handlerutils.RespondWithError(w, h.logger, http.StatusForbidden, models.ErrCodeCustomAddressNotAllowed,
		"This server does not allow choosing a provider's address", nil)
	return false
}

// respondConnectError answers a failed listing with its stable code.
func (h *Handler) respondConnectError(w http.ResponseWriter, preset string, err error) {
	var ce *ConnectError
	if !errors.As(err, &ce) {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to list the provider's models", err)
		return
	}
	messages := map[string]string{
		models.ErrCodeProviderUnreachable:  "Nothing answered at the provider's address",
		models.ErrCodeProviderKeyRejected:  "The provider rejected the key",
		models.ErrCodeProviderIncompatible: "The address did not answer as that kind of server",
		models.ErrCodeProviderUnavailable:  "The provider is not answering right now",
	}
	// The cause is logged, never returned: it can carry the provider's own text.
	h.logger.Info("provider listing failed", zap.String("preset", preset), zap.String("code", ce.Code), zap.Error(ce.Err))
	handlerutils.RespondWithErrorDetails(w, h.logger, http.StatusUnprocessableEntity, ce.Code, messages[ce.Code],
		map[string]string{"preset": preset}, nil)
}

// respondExists answers an attempt to add a second connection to a built-in
// provider.
func (h *Handler) respondExists(w http.ResponseWriter) {
	handlerutils.RespondWithError(w, h.logger, http.StatusConflict, models.ErrCodeProviderConnectionExists, ErrBuiltinExists.Error(), nil)
}

func badRequest(w http.ResponseWriter, logger *zap.Logger, message string) {
	handlerutils.RespondWithError(w, logger, http.StatusBadRequest, handlerutils.CodeNotSet, message, nil)
}

// --- Routes

func (h *Handler) handlePresets(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requireAccount(w, r); !ok {
		return
	}
	handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, h.offered())
}

func (h *Handler) handleList(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	conns, err := h.store.List(r.Context(), userID)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to list provider connections", err)
		return
	}
	handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, conns)
}

type createRequest struct {
	Preset  string `json:"preset"`
	Name    string `json:"name"`
	Flavor  Flavor `json:"flavor"`
	BaseURL string `json:"base_url"`
	Key     string `json:"key"`
	// CurrentPassword confirms the change. A session alone is not enough to
	// redirect where the account's conversations are sent.
	CurrentPassword string `json:"current_password"`
}

// connected is what adding a connection answers with: the connection, and the
// models its provider offers.
type connected struct {
	Connection Connection    `json:"connection"`
	Models     []ListedModel `json:"models"`
}

func (h *Handler) handleCreate(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	var req createRequest
	if err := handlerutils.DecodeJSON(r, &req); err != nil {
		badRequest(w, h.logger, "Invalid request body")
		return
	}
	h.createConnection(w, r, userID, req, false)
}

// Both editors check the current password and test the provider before
// storing the key. The signed panel only needs a success acknowledgment.
func (h *Handler) createConnection(w http.ResponseWriter, r *http.Request, userID uuid.UUID, req createRequest, panel bool) {
	preset, ok := findPreset(h.presets, req.Preset)
	if !ok {
		badRequest(w, h.logger, "Unknown preset")
		return
	}
	if !h.addressAllowed(w, preset) {
		return
	}
	nc, flavor, listURL, msg := resolveNew(preset, req)
	if msg != "" {
		badRequest(w, h.logger, msg)
		return
	}
	if !h.confirmOwner(w, r, userID, req.CurrentPassword) {
		return
	}
	names, err := h.store.connectionNames(r.Context(), userID, uuid.Nil)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to add the provider connection", err)
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		nc.Name = freeName(names, nc.Name)
	} else if nameTaken(names, nc.Name) {
		h.respondNameTaken(w, nc.Name)
		return
	}
	if preset.Builtin {
		exists, err := h.store.hasBuiltin(r.Context(), userID, preset.ID)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to add the provider connection", err)
			return
		}
		if exists {
			h.respondExists(w)
			return
		}
	}

	listed, err := h.lister.List(r.Context(), preset.target(flavor, listURL, nc.Key))
	if err != nil {
		h.respondConnectError(w, preset.ID, err)
		return
	}
	conn, err := h.store.Create(r.Context(), userID, nc)
	switch {
	case errors.Is(err, ErrBuiltinExists):
		h.respondExists(w)
	case err != nil:
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to add the provider connection", err)
	case panel:
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]bool{"saved": true})
	default:
		handlerutils.RespondWithJSON(w, h.logger, http.StatusCreated, connected{Connection: conn, Models: listed})
	}
}

// resolveNew checks a new connection against its preset. It returns the
// connection to store, the flavor and address to list it at, and a message
// when the request is not valid. Only Custom stores its flavor; a preset
// implies its own.
func resolveNew(preset Preset, req createRequest) (nc NewConnection, flavor Flavor, listURL, msg string) {
	nc = NewConnection{
		Preset:  preset.ID,
		Builtin: preset.Builtin,
		Name:    strings.TrimSpace(req.Name),
		Key:     strings.TrimSpace(req.Key),
	}
	flavor = preset.Flavor
	if nc.Name == "" {
		nc.Name = preset.Name
	}
	if len(nc.Name) > maxNameLen {
		return nc, "", "", "Name must be at most 100 characters"
	}
	if preset.ID == PresetCustom {
		if !req.Flavor.Valid() {
			return nc, "", "", "Choose what the server speaks: openai or anthropic"
		}
		flavor, nc.Flavor = req.Flavor, req.Flavor
		if strings.TrimSpace(req.Name) == "" {
			return nc, "", "", "Name the connection"
		}
	}
	if nc.Key == "" && preset.KeyRequired {
		return nc, "", "", "This provider needs an API key"
	}
	if nc.Key != "" {
		if _, err := checkKey(nc.Key); err != nil {
			return nc, "", "", err.Error()
		}
	}

	listURL = preset.BaseURL
	if preset.AddressEditable {
		raw := req.BaseURL
		if strings.TrimSpace(raw) == "" {
			raw = preset.BaseURL
		}
		if strings.TrimSpace(raw) == "" {
			return nc, "", "", "Enter the server's address"
		}
		addr, err := normalizeAddress(raw)
		if err != nil {
			return nc, "", "", err.Error()
		}
		listURL = addr
		nc.BaseURL = storedAddress(addr, preset)
	} else if strings.TrimSpace(req.BaseURL) != "" {
		return nc, "", "", "This provider's address is set by its preset"
	}
	return nc, flavor, listURL, ""
}

type updateRequest struct {
	Name            *string `json:"name"`
	BaseURL         *string `json:"base_url"`
	Key             *string `json:"key"`
	CurrentPassword string  `json:"current_password"`
}

func (h *Handler) connectionFor(w http.ResponseWriter, r *http.Request, userID uuid.UUID) (*ent.ProviderConnection, Preset, bool) {
	id, err := uuid.Parse(mux.Vars(r)["id"])
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusNotFound, handlerutils.CodeNotSet, "No such provider connection", nil)
		return nil, Preset{}, false
	}
	return h.connectionByID(w, r, userID, id)
}

// Use the authenticated account for both the web route and a signed panel
// request. A connection ID alone never authorizes access to its provider.
func (h *Handler) connectionByID(w http.ResponseWriter, r *http.Request, userID, id uuid.UUID) (*ent.ProviderConnection, Preset, bool) {
	row, err := h.store.get(r.Context(), userID, id)
	if errors.Is(err, ErrNotFound) {
		handlerutils.RespondWithError(w, h.logger, http.StatusNotFound, handlerutils.CodeNotSet, "No such provider connection", nil)
		return nil, Preset{}, false
	}
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the provider connection", err)
		return nil, Preset{}, false
	}
	return row, presetOf(h.presets, row.Preset), true
}

// storedAddress is what a connection stores for an address the account gave:
// empty when it is the preset's own, so the connection follows the preset if
// its default changes (as a local server's does with LOCAL_SERVER_HOST), and
// the address otherwise.
func storedAddress(addr string, preset Preset) string {
	if preset.BaseURL != "" {
		if def, err := normalizeAddress(preset.BaseURL); err == nil && def == addr {
			return ""
		}
	}
	return addr
}

// flavorOf is the API a stored connection speaks.
func flavorOf(row *ent.ProviderConnection, preset Preset) Flavor {
	if row.Flavor != "" {
		return Flavor(row.Flavor)
	}
	return preset.Flavor
}

// addressOf is where a stored connection is reached.
func addressOf(row *ent.ProviderConnection, preset Preset) string {
	if row.BaseURL != "" {
		return row.BaseURL
	}
	return preset.BaseURL
}

func (h *Handler) handleUpdate(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	row, preset, ok := h.connectionFor(w, r, userID)
	if !ok {
		return
	}
	var req updateRequest
	if err := handlerutils.DecodeJSON(r, &req); err != nil {
		badRequest(w, h.logger, "Invalid request body")
		return
	}

	h.updateConnection(w, r, userID, row, preset, req, false)
}

// A panel replacement supplies only a key and proof. Keep the existing
// connection ID, endpoint, model rows and account choices intact.
func (h *Handler) updateConnection(w http.ResponseWriter, r *http.Request, userID uuid.UUID, row *ent.ProviderConnection, preset Preset, req updateRequest, panel bool) {
	changes := Changes{}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" || len(name) > maxNameLen {
			badRequest(w, h.logger, "Name must be 1 to 100 characters")
			return
		}
		names, err := h.store.connectionNames(r.Context(), userID, row.ID)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to update the provider connection", err)
			return
		}
		if nameTaken(names, name) {
			h.respondNameTaken(w, name)
			return
		}
		changes.Name = &name
	}
	address := addressOf(row, preset)
	if req.BaseURL != nil {
		if !preset.AddressEditable {
			badRequest(w, h.logger, "This provider's address is set by its preset")
			return
		}
		addr, err := normalizeAddress(*req.BaseURL)
		if err != nil {
			badRequest(w, h.logger, err.Error())
			return
		}
		stored := storedAddress(addr, preset)
		changes.BaseURL, address = &stored, addr
	}
	if req.Key != nil {
		key := strings.TrimSpace(*req.Key)
		if key == "" && preset.KeyRequired {
			badRequest(w, h.logger, "This provider needs an API key")
			return
		}
		if key != "" {
			if _, err := checkKey(key); err != nil {
				badRequest(w, h.logger, err.Error())
				return
			}
		}
		changes.Key = &key
	}

	// Pointing a connection somewhere else, or at someone else's key, needs the
	// owner, and is checked before it is saved. A rename needs neither.
	var listed []ListedModel
	if changes.BaseURL != nil || changes.Key != nil {
		if !h.addressAllowed(w, preset) || !h.confirmOwner(w, r, userID, req.CurrentPassword) {
			return
		}
		key, err := h.keyFor(row, changes)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the provider connection", err)
			return
		}
		listed, err = h.lister.List(r.Context(), preset.target(flavorOf(row, preset), address, key))
		if err != nil {
			h.respondConnectError(w, preset.ID, err)
			return
		}
	}

	conn, err := h.store.Update(r.Context(), userID, row.ID, changes)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to update the provider connection", err)
		return
	}
	if panel {
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]bool{"saved": true})
		return
	}
	if listed == nil {
		listed = []ListedModel{}
	}
	handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, connected{Connection: conn, Models: listed})
}

// keyFor is the key a connection will have after changes.
func (h *Handler) keyFor(row *ent.ProviderConnection, changes Changes) (string, error) {
	if changes.Key != nil {
		return *changes.Key, nil
	}
	return h.store.keyOf(row)
}

func (h *Handler) handleDelete(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	row, _, ok := h.connectionFor(w, r, userID)
	if !ok {
		return
	}
	h.deleteConnection(w, r, userID, row)
}

// Both entry points refuse removal of the account's default provider.
func (h *Handler) deleteConnection(w http.ResponseWriter, r *http.Request, userID uuid.UUID, row *ent.ProviderConnection) {
	inUse, err := h.store.defaultModelOn(r.Context(), userID, row.ID)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to delete the provider connection", err)
		return
	}
	if inUse {
		h.respondDefaultInUse(w)
		return
	}
	// Its models go with it (ADR 0x027): a chat on one falls back to the
	// default model, and a job on one fails clearly.
	if err := h.store.Delete(r.Context(), userID, row.ID); err != nil && !errors.Is(err, ErrNotFound) {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to delete the provider connection", err)
		return
	}
	handlerutils.RespondWithNoContent(w)
}

func (h *Handler) handleModels(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	row, preset, ok := h.connectionFor(w, r, userID)
	if !ok || !h.addressAllowed(w, preset) {
		return
	}
	listed, ok := h.modelListing(w, r, row, preset)
	if !ok {
		return
	}
	merged, err := h.store.withEnabled(r.Context(), row.ID, listed)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the connection's models", err)
		return
	}
	handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, merged)
}

// Both pickers use the same provider request and capability rules. Keep the
// decrypted key here, even when the caller is the paired Discord service.
func (h *Handler) modelListing(w http.ResponseWriter, r *http.Request, row *ent.ProviderConnection, preset Preset) ([]ListedModel, bool) {
	key, err := h.store.keyOf(row)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the provider connection", err)
		return nil, false
	}
	flavor := flavorOf(row, preset)
	listed, err := h.lister.List(r.Context(), preset.target(flavor, addressOf(row, preset), key))
	if err != nil {
		h.respondConnectError(w, preset.ID, err)
		return nil, false
	}
	return withKnownSpeechModels(preset, withKnownCapabilities(preset, flavor, listed)), true
}

// withKnownCapabilities fills in what is known where the provider reported
// nothing: a built-in provider's models the app already knows (models.CatalogModel),
// that Anthropic-compatible servers take tools, and that Anthropic's own models
// take images too. Anything still unknown is left for the account to confirm.
func withKnownCapabilities(preset Preset, flavor Flavor, listed []ListedModel) []ListedModel {
	yes := true
	for i := range listed {
		// A built-in provider's model the app already knows: what it knows.
		if preset.Builtin {
			if cfg := models.CatalogModel(listed[i].ID); cfg != nil && string(cfg.Provider) == preset.ID {
				tools, vision := cfg.ToolSupport, cfg.VisionSupport
				if listed[i].ToolSupport == nil {
					listed[i].ToolSupport = &tools
				}
				if listed[i].VisionSupport == nil {
					listed[i].VisionSupport = &vision
				}
			}
		}
		// ----[ Google image input ]----\
		// Google's compatible endpoint can return a resource name. Strip the
		// prefix only for this lookup so requests still use the provider's ID.
		if preset.Builtin && preset.ID == string(models.ModelProviderGoogle) && listed[i].VisionSupport == nil {
			modelName := strings.TrimPrefix(listed[i].ID, "models/")
			// These Gemini models accept images but are absent from the deployment
			// catalog. Keep unknown models (including audio models) unconfirmed.
			switch modelName {
			case "gemini-4-argon", "gemini-4-carbon", "gemini-4-hydrogen", "gemini-4-neon":
				listed[i].VisionSupport = &yes
			default:
				if known := models.CatalogModel(modelName); known != nil && known.Provider == models.ModelProviderGoogle {
					vision := known.VisionSupport
					listed[i].VisionSupport = &vision
				}
			}
		}
		// ------- /
		if flavor == FlavorAnthropic && listed[i].ToolSupport == nil {
			listed[i].ToolSupport = &yes
		}
		if preset.ID == "anthropic" && listed[i].VisionSupport == nil {
			listed[i].VisionSupport = &yes
		}
	}
	return listed
}

type setModelsRequest struct {
	Models []ModelChoice `json:"models"`
}

// handleSetModels enables and disables models on a connection. It changes no
// key, so it needs no password. A model enabled for the first time must be in
// the connection's listing, so this lists the provider only when there is one.
func (h *Handler) handleSetModels(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.requireAccount(w, r)
	if !ok {
		return
	}
	row, preset, ok := h.connectionFor(w, r, userID)
	if !ok {
		return
	}
	var req setModelsRequest
	if err := handlerutils.DecodeJSON(r, &req); err != nil || len(req.Models) == 0 || len(req.Models) > maxListModels {
		badRequest(w, h.logger, "Send the models to enable or disable")
		return
	}
	fresh, err := h.store.NewModelIDs(r.Context(), row.ID, listedChoices(preset, req.Models))
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the connection's models", err)
		return
	}
	if len(fresh) > 0 && !h.inListing(w, r, row, preset, fresh) {
		return
	}
	if !h.saveModelChoices(w, r, userID, row, req.Models) {
		return
	}
	enabled, err := h.store.withEnabled(r.Context(), row.ID, nil)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the connection's models", err)
		return
	}
	handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, enabled)
}

// Apply one provider's changes in a transaction. The same default-model
// protection and account limits apply to the web picker and the panel.
func (h *Handler) saveModelChoices(w http.ResponseWriter, r *http.Request, userID uuid.UUID, row *ent.ProviderConnection, choices []ModelChoice) bool {
	err := h.store.SetModels(r.Context(), userID, row, choices)
	var unknown *UnknownModelError
	var taken *ModelNameTakenError
	switch {
	case errors.Is(err, ErrInvalidModelID), errors.Is(err, ErrInvalidModelName), errors.Is(err, ErrTooManyModels),
		errors.Is(err, ErrInvalidVoices), errors.Is(err, ErrInvalidModelKind), errors.As(err, &unknown):
		badRequest(w, h.logger, err.Error())
		return false
	case errors.As(err, &taken):
		handlerutils.RespondWithError(w, h.logger, http.StatusConflict, models.ErrCodeModelNameTaken, err.Error(), nil)
		return false
	case errors.Is(err, ErrModelsChanged):
		handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, err.Error(), nil)
		return false
	case errors.Is(err, ErrDefaultModelInUse):
		h.respondDefaultInUse(w)
		return false
	case err != nil:
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to change the connection's models", err)
		return false
	}
	return true
}

// panelProvider returns the information needed to confirm a change without
// exposing the stored key, URL path, query parameters or provider headers.
func (h *Handler) panelProvider(w http.ResponseWriter, r *http.Request, connection Connection) (map[string]any, bool) {
	preset := presetOf(h.presets, connection.Preset)
	address := connection.BaseURL
	if address == "" {
		address = preset.BaseURL
	}
	target, err := url.Parse(address)
	if err != nil || target.Host == "" {
		badRequest(w, h.logger, "Check the provider address in WhatIff")
		return nil, false
	}
	// Include offline bots' possible assignments and audio models in the
	// removal preview. The local service matches these IDs to its task files.
	enabled, err := h.store.enabledModels(r.Context(), connection.ID)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read provider models", err)
		return nil, false
	}
	modelIDs := make([]string, 0, len(enabled))
	for _, model := range enabled {
		modelIDs = append(modelIDs, model.ID.String())
	}
	slices.Sort(modelIDs)
	// Bind a pending edit to the reviewed destination and set of models.
	// A change made in another panel invalidates the old confirmation.
	revision := sha256.Sum256([]byte(fmt.Sprintf("%s\n%d\n%s\n%s\n%s", connection.ID, connection.UpdatedAt.UnixNano(), connection.Name, address, strings.Join(modelIDs, ","))))
	return map[string]any{
		"id": connection.ID, "name": connection.Name, "preset": connection.Preset, "hint": connection.Hint,
		"origin": target.Scheme + "://" + target.Host, "model_ids": modelIDs, "revision": fmt.Sprintf("%x", revision),
	}, true
}

// ManageProviders is reachable only through the signed owner sandbox on a
// deployment where accounts supply keys. No Discord command handles secrets.
func (h *Handler) ManageProviders(w http.ResponseWriter, r *http.Request, userID uuid.UUID, action string, connectionID uuid.UUID, details json.RawMessage) {
	// ----[ Provider menu ]----\
	// List existing connections locally, even if a provider is currently
	// unreachable. Show only presets this deployment allows the account to add.
	if action == "provider_settings" {
		connections, err := h.store.List(r.Context(), userID)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to list providers", err)
			return
		}
		providers := make([]map[string]any, 0, len(connections))
		for _, connection := range connections {
			provider, ok := h.panelProvider(w, r, connection)
			if !ok {
				return
			}
			providers = append(providers, provider)
		}
		presets := make([]map[string]any, 0, len(h.presets))
		for _, preset := range h.offered() {
			// A preset URL may contain private routing details. Expose its
			// origin only. An empty editable address uses the server default.
			origin := ""
			if preset.BaseURL != "" {
				target, err := url.Parse(preset.BaseURL)
				if err != nil || target.Host == "" {
					continue
				}
				origin = target.Scheme + "://" + target.Host
			}
			presets = append(presets, map[string]any{
				"id": preset.ID, "name": preset.Name, "builtin": preset.Builtin, "origin": origin,
				"key_required": preset.KeyRequired, "address_editable": preset.AddressEditable,
			})
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"providers": providers, "presets": presets})
		return
	}
	// ------- /

	// ----[ Confirm one change ]----\
	// Decode credentials only after the signed owner checks. Never forward
	// the request as a generic update, which could redirect an existing key.
	var change struct {
		createRequest
		Revision string `json:"revision"`
	}
	if len(details) > 16384 || json.Unmarshal(details, &change) != nil {
		badRequest(w, h.logger, "Invalid provider change")
		return
	}
	if action == "add_provider" {
		h.createConnection(w, r, userID, change.createRequest, true)
		return
	}
	row, preset, ok := h.connectionByID(w, r, userID, connectionID)
	if !ok {
		return
	}
	current, ok := h.panelProvider(w, r, toConnection(row))
	if !ok {
		return
	}
	if change.Revision != current["revision"] {
		handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, "Reload the provider before making changes", nil)
		return
	}
	switch action {
	case "replace_provider_key":
		if strings.TrimSpace(change.Key) == "" {
			badRequest(w, h.logger, "Enter a replacement key")
			return
		}
		h.updateConnection(w, r, userID, row, preset, updateRequest{Key: &change.Key, CurrentPassword: change.CurrentPassword}, true)
	case "remove_provider":
		// Removing a provider also removes its models. Require an explicit
		// password confirmation here even though the web session can delete.
		if h.confirmOwner(w, r, userID, change.CurrentPassword) {
			h.deleteConnection(w, r, userID, row)
		}
	}
	// ------- /
}

// ManageChatModels serves only the signed owner panel. An empty connection
// selects the provider list. A specific connection permits chat toggles only.
func (h *Handler) ManageChatModels(w http.ResponseWriter, r *http.Request, userID, connectionID uuid.UUID, enable []string, disable []uuid.UUID) {
	// ----[ Connected providers ]----\
	// Never serialize a Connection here. Even its address and key hint belong
	// only to the account's full provider settings.
	if connectionID == uuid.Nil {
		connections, err := h.store.List(r.Context(), userID)
		if err != nil {
			handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to list providers", err)
			return
		}
		providers := make([]map[string]string, 0, len(connections))
		for _, connection := range connections {
			providers = append(providers, map[string]string{"id": connection.ID.String(), "name": connection.Name})
		}
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"providers": providers})
		return
	}
	// ------- /

	// ----[ Current catalog and saved choices ]----\
	// Fetch the provider again on save. Only currently offered chat models
	// can be enabled. An enabled model removed upstream can still be disabled.
	row, preset, ok := h.connectionByID(w, r, userID, connectionID)
	if !ok || !h.addressAllowed(w, preset) {
		return
	}
	listed, ok := h.modelListing(w, r, row, preset)
	if !ok {
		return
	}
	rows, err := h.store.modelRows(r.Context(), connectionID)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read models", err)
		return
	}
	// ------- /

	// ----[ Match changes against the exact provider ]----\
	// New models have only the provider's string ID. Disabling requires the
	// account's existing UUID so WhyNott can check every bot's assignments.
	available := make(map[string]ModelChoice)
	enabled := make(map[uuid.UUID]string)
	catalog := make([]map[string]any, 0, len(listed))
	for _, model := range mergeConnectionModels(listed, rows) {
		stored := rows[model.ID]
		// Keep previously enabled specialists reachable only for removal. A
		// submitted enable list must pass the same check as the displayed list.
		if !model.Enabled && model.cannotReply(preset.ID) {
			continue
		}
		if model.Kind.IsAudio() || (stored != nil && models.ModelKind(stored.Kind).IsAudio()) {
			continue
		}
		var modelID *uuid.UUID
		if model.Enabled {
			modelID = &stored.ID
			enabled[stored.ID] = model.ID
		} else {
			// Reactivating an existing row keeps its name and confirmed flags,
			// even when the provider has changed its suggested defaults.
			if stored != nil {
				model.DisplayName = stored.DisplayName
				model.ToolSupport, model.VisionSupport = capabilitiesOf(stored)
			}
			available[model.ID] = ModelChoice{ID: model.ID, Enabled: true, DisplayName: listedName(model.ListedModel), ToolSupport: model.ToolSupport, VisionSupport: model.VisionSupport}
		}
		catalog = append(catalog, map[string]any{"id": model.ID, "name": listedName(model.ListedModel), "model_id": modelID, "vision": model.VisionSupport, "tools": model.ToolSupport})
	}
	if len(enable)+len(disable) == 0 {
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]any{"models": catalog})
		return
	}
	// Consume each ID once. Reject a stale or duplicated choice before any
	// changes reach the transaction, leaving other models untouched.
	choices := make([]ModelChoice, 0, len(enable)+len(disable))
	for _, name := range enable {
		choice, found := available[name]
		if !found || name != strings.TrimSpace(name) {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, ErrModelsChanged.Error(), nil)
			return
		}
		choices = append(choices, choice)
		delete(available, name)
	}
	for _, modelID := range disable {
		name, found := enabled[modelID]
		if !found {
			handlerutils.RespondWithError(w, h.logger, http.StatusConflict, handlerutils.CodeNotSet, ErrModelsChanged.Error(), nil)
			return
		}
		choices = append(choices, ModelChoice{ID: name, Enabled: false})
		delete(enabled, modelID)
	}
	if h.saveModelChoices(w, r, userID, row, choices) {
		handlerutils.RespondWithJSON(w, h.logger, http.StatusOK, map[string]bool{"saved": true})
	}
	// ------- /
}

// inListing checks that every id is one the connection's provider lists, and
// answers the request when one isn't or the provider can't be reached.
func (h *Handler) inListing(w http.ResponseWriter, r *http.Request, row *ent.ProviderConnection, preset Preset, ids []string) bool {
	if !h.addressAllowed(w, preset) {
		return false
	}
	key, err := h.store.keyOf(row)
	if err != nil {
		handlerutils.RespondWithError(w, h.logger, http.StatusInternalServerError, handlerutils.CodeNotSet, "Failed to read the provider connection", err)
		return false
	}
	listed, err := h.lister.List(r.Context(), preset.target(flavorOf(row, preset), addressOf(row, preset), key))
	if err != nil {
		h.respondConnectError(w, preset.ID, err)
		return false
	}
	offered := make(map[string]bool, len(listed))
	for _, m := range listed {
		offered[m.ID] = true
	}
	for _, id := range ids {
		if !offered[id] {
			badRequest(w, h.logger, (&UnknownModelError{ID: id}).Error())
			return false
		}
	}
	return true
}

// respondNameTaken answers a name the account already uses for another
// connection.
func (h *Handler) respondNameTaken(w http.ResponseWriter, name string) {
	handlerutils.RespondWithError(w, h.logger, http.StatusConflict, models.ErrCodeConnectionNameTaken,
		fmt.Sprintf("You already have a provider called %s; choose another name", name), nil)
}

// respondDefaultInUse answers a change that would take away the account's
// default model.
func (h *Handler) respondDefaultInUse(w http.ResponseWriter) {
	handlerutils.RespondWithError(w, h.logger, http.StatusConflict, models.ErrCodeDefaultModelInUse, ErrDefaultModelInUse.Error(), nil)
}
