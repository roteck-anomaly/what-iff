package providerconnections

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/theimaginaryfoundation/what-iff/internal/models"
)

// The same model ID can have different output limits on two connections. A third connection can be offline.
func TestConnectionOutputLimits(t *testing.T) {
	fixture := newFixture(t)
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v1beta/models":
			if request.Header.Get("x-goog-api-key") != aliceOpenAI {
				writer.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(writer, `{"models":[{"name":"models/shared","inputTokenLimit":99999,"outputTokenLimit":3072},{"name":"models/other","supportedGenerationMethods":["embedContent"]}]}`)
		case "/compatible/models":
			_, _ = fmt.Fprint(writer, `{"object":"list","data":[{"id":"shared","top_provider":{"max_completion_tokens":7000}},{"id":"unknown","context_length":99999},{"id":"chat","model_spec":{"capabilities":{"supportsVision":false}}}]}`)
		case "/v1/models":
			_, _ = fmt.Fprint(writer, `{"data":[{"id":"shared","type":"model","max_tokens":64000}],"has_more":false}`)
		default:
			writer.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	resolver := NewResolver(fixture.store, Presets(map[models.ModelProvider]string{models.ModelProviderGoogle: server.URL + "/v1beta/openai/"}, "localhost"))
	google, err := fixture.store.SetBuiltinKey(ctx, fixture.alice, models.ModelProviderGoogle, aliceOpenAI)
	require.NoError(t, err)
	compatible, err := fixture.store.Create(ctx, fixture.alice, NewConnection{Preset: PresetCustom, Name: "Compatible", Flavor: FlavorOpenAI, BaseURL: server.URL + "/compatible"})
	require.NoError(t, err)
	anthropic, err := fixture.store.Create(ctx, fixture.alice, NewConnection{Preset: PresetCustom, Name: "Messages", Flavor: FlavorAnthropic, BaseURL: server.URL})
	require.NoError(t, err)
	offline, err := fixture.store.Create(ctx, fixture.alice, NewConnection{Preset: PresetCustom, Name: "Offline", Flavor: FlavorOpenAI, BaseURL: server.URL + "/offline"})
	require.NoError(t, err)
	available := []*models.Model{
		{ID: uuid.New(), Name: "models/shared", ConnectionID: &google.ID},
		{ID: uuid.New(), Name: "shared", ConnectionID: &compatible.ID},
		{ID: uuid.New(), Name: "shared", ConnectionID: &anthropic.ID},
		{ID: uuid.New(), Name: "unknown", ConnectionID: &compatible.ID},
		{ID: uuid.New(), Name: "shared", ConnectionID: &offline.ID},
		{ID: uuid.New(), Name: "other", ConnectionID: &google.ID},
		{ID: uuid.New(), Name: "chat", ConnectionID: &compatible.ID, VisionSupport: true},
	}
	lister := NewLister(server.Client(), false)
	require.Equal(t, map[uuid.UUID]models.ConnectionModelInfo{available[0].ID: {OutputLimit: 3072}, available[1].ID: {OutputLimit: 7000}, available[2].ID: {OutputLimit: 64000}, available[5].ID: {CannotChat: true}, available[6].ID: {NoVision: true}}, resolver.OutputLimits(ctx, lister, fixture.alice, available))
	require.Empty(t, resolver.OutputLimits(ctx, lister, fixture.bob, available))
	require.Empty(t, resolver.OutputLimits(ctx, NewLister(server.Client(), true), fixture.alice, available))
}

func TestResolverEndpoint(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	presets := Presets(map[models.ModelProvider]string{models.ModelProviderOpenAI: "https://api.openai.example/v1"}, "localhost")
	r := NewResolver(f.store, presets)

	ollama, err := f.store.Create(ctx, f.alice, NewConnection{Preset: PresetOllama, Name: "Ollama"})
	require.NoError(t, err)
	custom, err := f.store.Create(ctx, f.alice, NewConnection{Preset: PresetCustom, Name: "Mine", Flavor: FlavorAnthropic, BaseURL: "http://localhost:9000", Key: aliceOpenAI})
	require.NoError(t, err)
	builtin, err := f.store.SetBuiltinKey(ctx, f.alice, models.ModelProviderOpenAI, aliceOpenAI)
	require.NoError(t, err)

	got, err := r.Endpoint(ctx, f.alice, ollama.ID)
	require.NoError(t, err)
	require.Equal(t, Endpoint{Preset: PresetOllama, Flavor: FlavorOpenAI, BaseURL: "http://localhost:11434/v1"}, got,
		"a connection without an address is reached at its preset's, with no key")

	got, err = r.Endpoint(ctx, f.alice, custom.ID)
	require.NoError(t, err)
	require.Equal(t, Endpoint{Preset: PresetCustom, Flavor: FlavorAnthropic, BaseURL: "http://localhost:9000", Key: aliceOpenAI}, got,
		"its own address, flavor and key, decrypted")

	_, err = r.Endpoint(ctx, f.bob, ollama.ID)
	require.ErrorIs(t, err, ErrNotFound, "another account's connection is not found")
	_, err = r.Endpoint(ctx, f.alice, uuid.New())
	require.ErrorIs(t, err, ErrNotFound)

	saved := CustomAddressesAllowed
	t.Cleanup(func() { CustomAddressesAllowed = saved })
	CustomAddressesAllowed = func() bool { return false }
	_, err = r.Endpoint(ctx, f.alice, ollama.ID)
	require.ErrorIs(t, err, ErrAddressNotAllowed, "connections already stored stop when custom addresses are turned off")
	_, err = r.Endpoint(ctx, f.alice, custom.ID)
	require.ErrorIs(t, err, ErrAddressNotAllowed)
	got, err = r.Endpoint(ctx, f.alice, builtin.ID)
	require.NoError(t, err, "a built-in provider's fixed address is still allowed")
	require.Equal(t, "https://api.openai.example/v1", got.BaseURL)
}
