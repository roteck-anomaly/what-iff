package providerconnections

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/theimaginaryfoundation/what-iff/internal/agent/provider"
	"github.com/theimaginaryfoundation/what-iff/internal/models"
	"golang.org/x/sync/errgroup"
)

// Endpoint is where a stored connection is reached for chat, and with what key.
type Endpoint struct {
	Preset  string
	Flavor  Flavor
	BaseURL string
	// Key is the connection's key, decrypted, or empty when it has none.
	Key string
}

// ErrAddressNotAllowed is returned for a connection at an address the account
// chose, on a deployment that does not allow choosing one.
var ErrAddressNotAllowed = errors.New("this server does not allow choosing a provider's address")

// Resolver finds the endpoint behind an account's connection, for the agent's
// chat, subagent and job calls on that connection's models.
type Resolver struct {
	store   *Store
	presets []Preset
}

// NewResolver builds a Resolver over the same store and presets as the routes.
func NewResolver(store *Store, presets []Preset) *Resolver {
	return &Resolver{store: store, presets: presets}
}

// Endpoint returns where the account's connection is reached. It refuses a
// connection the account does not own (ErrNotFound), and, like the routes, one
// whose address the account chose when CustomAddressesAllowed is false.
func (r *Resolver) Endpoint(ctx context.Context, userID, connectionID uuid.UUID) (Endpoint, error) {
	row, err := r.store.get(ctx, userID, connectionID)
	if err != nil {
		return Endpoint{}, err
	}
	preset := presetOf(r.presets, row.Preset)
	if preset.AddressEditable && !CustomAddressesAllowed() {
		return Endpoint{}, ErrAddressNotAllowed
	}
	key, err := r.store.keyOf(row)
	if err != nil {
		return Endpoint{}, err
	}
	return Endpoint{Preset: row.Preset, Flavor: flavorOf(row, preset), BaseURL: addressOf(row, preset), Key: key}, nil
}

// OutputLimits lists each enabled connection once for a signed catalog request. A lookup failure
// leaves that connection's limits unknown without preventing the other models from being edited.
func (r *Resolver) OutputLimits(ctx context.Context, lister *Lister, userID uuid.UUID, available []*models.Model) map[uuid.UUID]int {
	limits := make(map[uuid.UUID]int)
	if lister.mock {
		return limits
	}
	// Keep identical model names from different connections separate. Never take a destination or key from the bridge.
	connections := make(map[uuid.UUID][]*models.Model)
	for _, model := range available {
		if model.ConnectionID != nil && !model.Deleted && model.EffectiveKind() == models.ModelKindChat {
			connections[*model.ConnectionID] = append(connections[*model.ConnectionID], model)
		}
	}
	// Bound the whole refresh, including slow connections, inside the panel's ten-second request timeout.
	// Keep the existing listing transport and prevent redirects from carrying credentials elsewhere.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if lister.httpClient != nil {
		client.Transport = lister.httpClient.Transport
		client.Timeout = lister.httpClient.Timeout
	}
	listing := NewLister(&client, false)
	var requests errgroup.Group
	var lock sync.Mutex
	requests.SetLimit(4)
	for connectionID, enabled := range connections {
		requests.Go(func() error {
			endpoint, err := r.Endpoint(ctx, userID, connectionID)
			if err != nil {
				return nil
			}
			reported := make(map[string]int)
			if endpoint.Preset == string(models.ModelProviderGoogle) {
				// Google's compatible listing omits outputTokenLimit. Query its native catalog on the same configured host.
				address := provider.GeminiNativeBaseURL(endpoint.BaseURL) + "/models?pageSize=1000"
				pageToken := ""
				for page := 0; page < maxListPages; page++ {
					request, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"&pageToken="+url.QueryEscape(pageToken), nil)
					if err != nil {
						break
					}
					request.Header.Set("x-goog-api-key", endpoint.Key)
					response, err := client.Do(request)
					if err != nil {
						break
					}
					var result struct {
						Models []struct {
							Name        string `json:"name"`
							OutputLimit int    `json:"outputTokenLimit"`
						} `json:"models"`
						Next string `json:"nextPageToken"`
					}
					err = json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&result)
					_ = response.Body.Close()
					if err != nil || response.StatusCode != http.StatusOK {
						break
					}
					for _, entry := range result.Models {
						reported[entry.Name] = entry.OutputLimit
						reported[strings.TrimPrefix(entry.Name, "models/")] = entry.OutputLimit
					}
					if result.Next == "" || result.Next == pageToken {
						break
					}
					pageToken = result.Next
				}
			} else {
				// Request only the catalog. Skip optional key checks and additional local capability calls.
				listed, err := listing.List(ctx, Target{Flavor: endpoint.Flavor, BaseURL: endpoint.BaseURL, Key: endpoint.Key})
				if err != nil {
					return nil
				}
				for _, entry := range listed {
					reported[entry.ID] = entry.OutputLimit
				}
			}
			// Only return enabled model IDs and positive limits. No credential or raw response leaves the resolver.
			lock.Lock()
			for _, model := range enabled {
				if limit := reported[model.Name]; limit > 0 {
					limits[model.ID] = limit
				}
			}
			lock.Unlock()
			return nil
		})
	}
	_ = requests.Wait()
	return limits
}
