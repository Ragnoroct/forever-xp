package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

var releaseVersion = regexp.MustCompile(`^[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$`)
var playerEvent = regexp.MustCompile(`^PLAYER_[A-Z_]{1,32}$`)

type deviceAPI struct {
	store           *store
	players         map[string]bool
	refresh         func()
	channelsForUser func(context.Context, string) ([]trackingChannel, error)
}

const (
	deviceAPIVersion = 1
	apiBodyLimit     = 64 << 10
	pairBodyLimit    = 1 << 10
	pairBurst        = 20
	pairRefillTime   = 3 * time.Second
)

// The ingress can collapse all client addresses into one local connection.
// Use a service-wide limit without trusting client-supplied proxy headers.
type pairLimiter struct {
	mu         sync.Mutex
	credits    time.Duration
	lastRefill time.Time
}

func (l *pairLimiter) allow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if now.After(l.lastRefill) {
		timeSinceRefill := min(now.Sub(l.lastRefill), pairBurst*pairRefillTime)
		l.credits = min(l.credits+timeSinceRefill, pairBurst*pairRefillTime)
		l.lastRefill = now
	}
	if l.credits < pairRefillTime {
		return false
	}
	l.credits -= pairRefillTime
	return true
}

func (api deviceAPI) handler() http.Handler {
	limit := &pairLimiter{}
	mux := http.NewServeMux()
	handleDevice := func(pattern string, handler func(http.ResponseWriter, *http.Request, deviceSession)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if device, ok := api.device(w, r); ok {
				handler(w, r, device)
			}
		})
	}
	linkChannel := func(w http.ResponseWriter, r *http.Request) {
		if !limit.allow(time.Now()) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		api.pair(w, r)
	}
	mux.HandleFunc("POST /api/v1/pair", linkChannel)
	mux.HandleFunc("POST /api/v1/channel-links", linkChannel)
	handleDevice("GET /api/v1/status", deviceStatus)
	handleDevice("GET /api/v1/channel-links", api.linkedChannels)
	handleDevice("DELETE /api/v1/channel-links/{id}", api.unlinkChannel)
	handleDevice("GET /api/v1/characters", api.characters)
	handleDevice("PUT /api/v1/characters", api.updateCatalog)
	handleDevice("PUT /api/v1/characters/{id}/snapshot", api.saveSnapshot)
	handleDevice("PUT /api/v1/characters/{id}/channel", api.assignChannel)
	handleDevice("GET /api/v1/channels", api.channels)
	handleDevice("PUT /api/v1/channels/{id}/selection", api.setSelection)
	// A method-agnostic fallback masks wrong methods and unknown paths.
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		// API paths use literal ASCII segments. Reject aliases before ServeMux can redirect.
		if !strings.HasPrefix(r.URL.Path, "/") || path.Clean(r.URL.Path) != r.URL.Path || r.URL.EscapedPath() != r.URL.Path {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func deviceStatus(w http.ResponseWriter, _ *http.Request, _ deviceSession) {
	writeJSON(w, struct {
		Service              string `json:"service"`
		APIVersion           int    `json:"api_version"`
		ChannelLinking       bool   `json:"channel_linking"`
		CharacterReplacement bool   `json:"character_replacement"`
	}{Service: "forever-xp", APIVersion: deviceAPIVersion,
		ChannelLinking: true, CharacterReplacement: true})
}

func (api deviceAPI) channels(w http.ResponseWriter, r *http.Request, device deviceSession) {
	channels, _, err := api.liveChannels(r.Context(), device)
	if err != nil {
		apiError(w, "list available channels")
		return
	}
	selections, err := api.store.primaryCharacters(r.Context(), device.owner)
	if err != nil {
		apiError(w, "load channel selections")
		return
	}
	for i := range channels {
		channels[i].Primary = selections[channels[i].ID]
	}
	writeJSON(w, channels)
}

func (api deviceAPI) setSelection(w http.ResponseWriter, r *http.Request, device deviceSession) {
	var change struct {
		IDs     []string `json:"character_ids"`
		Primary string   `json:"primary_character_id"`
	}
	if !readJSON(w, r, &change, apiBodyLimit) {
		return
	}
	if change.IDs == nil || len(change.IDs) > 100 || (change.Primary != "" && !slices.Contains(change.IDs, change.Primary)) {
		http.Error(w, "Invalid character selection", http.StatusBadRequest)
		return
	}
	_, access, err := api.liveChannels(r.Context(), device)
	if err != nil {
		apiError(w, "check channel access")
		return
	}
	channel := r.PathValue("id")
	if !access.channels[channel] {
		deviceError(w, errForbidden, "check channel access")
		return
	}
	catalog, err := api.store.characters(r.Context(), device.owner)
	if err != nil {
		apiError(w, "load character catalog for selection")
		return
	}
	seen := make(map[string]bool, len(change.IDs))
	for _, id := range change.IDs {
		if seen[id] {
			http.Error(w, "Invalid character selection", http.StatusBadRequest)
			return
		}
		if !slices.ContainsFunc(catalog, func(c character) bool { return c.ID == id }) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		seen[id] = true
	}
	if err := api.store.writeSelection(r.Context(), channel, device.owner, change.IDs, change.Primary, &access); err != nil {
		deviceError(w, err, "save channel selection")
		return
	}
	api.refresh()
	w.WriteHeader(http.StatusNoContent)
}

func (api deviceAPI) pair(w http.ResponseWriter, r *http.Request) {
	var body struct{ Code string }
	if decodeJSON(w, r, &body, pairBodyLimit) != "" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	ctx := r.Context()
	grant, err := api.store.pairingGrant(ctx, body.Code, time.Now())
	if errors.Is(err, errUnauthorized) || (err == nil && !allowedPlayer(api.players, grant.user)) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		log.Print("device API: check pairing code failed")
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var token string
	if len(r.Header.Values("Authorization")) != 0 {
		device, ok := api.device(w, r)
		if !ok {
			return
		}
		if device.owner != grant.user {
			deviceError(w, errForbidden, "check pairing account")
			return
		}
		token = requestToken(r)
	}
	channels, err := api.channelsForUser(ctx, grant.user)
	if err != nil {
		apiError(w, "check pairing channel")
		return
	}
	if !slices.ContainsFunc(channels, func(c trackingChannel) bool { return c.ID == grant.channel }) {
		deviceError(w, errForbidden, "check pairing channel")
		return
	}
	token, err = api.store.redeemCode(ctx, grant, token, time.Now())
	if err != nil {
		deviceError(w, err, "redeem pairing code")
		return
	}
	writeJSON(w, struct {
		Token    string `json:"device_token"`
		Username string `json:"discord_username"`
		Channel  string `json:"channel_id"`
	}{token, grant.username, grant.channel})
}

func requestToken(r *http.Request) string {
	authorization := r.Header.Values("Authorization")
	if len(authorization) != 1 {
		return ""
	}
	scheme, token, found := strings.Cut(authorization[0], " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || len(token) != 43 {
		return ""
	}
	return token
}

func (api deviceAPI) linkedChannels(w http.ResponseWriter, r *http.Request, device deviceSession) {
	ctx := r.Context()
	scope, err := deviceChannels(ctx, api.store.db, device)
	if err != nil {
		apiError(w, "list linked channels")
		return
	}
	names := make(map[string]string, len(scope))
	if len(scope) != 0 {
		rooms, err := api.channelsForUser(ctx, device.owner)
		if errors.Is(err, errBrokerThrottled) {
			// Setup retries failures promptly. A successful response would cache
			// the temporary loss of access as unavailable boards for a minute.
			http.Error(w, "Checking Discord channel access. Try again shortly.", http.StatusServiceUnavailable)
			return
		}
		if err == nil {
			for _, room := range rooms {
				names[room.ID] = room.Name
			}
		}
	}
	type linkedChannel struct {
		ID        string `json:"channel_id"`
		Name      string `json:"name"`
		Available bool   `json:"available"`
	}
	result := make([]linkedChannel, 0, len(scope))
	for id := range scope {
		name, available := names[id]
		if !available {
			name = "Unavailable board"
		}
		result = append(result, linkedChannel{ID: id, Name: name, Available: available})
	}
	slices.SortFunc(result, func(a, b linkedChannel) int {
		if a.Available != b.Available {
			if a.Available {
				return -1
			}
			return 1
		}
		if byName := cmp.Compare(a.Name, b.Name); byName != 0 {
			return byName
		}
		return cmp.Compare(a.ID, b.ID)
	})
	writeJSON(w, result)
}

func (api deviceAPI) unlinkChannel(w http.ResponseWriter, r *http.Request, device deviceSession) {
	channel := r.PathValue("id")
	if !validID(channel) {
		http.Error(w, "Send a Discord channel ID", http.StatusBadRequest)
		return
	}
	if err := api.store.unlinkChannel(r.Context(), device, channel, time.Now()); err != nil {
		deviceError(w, err, "unlink Discord channel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (api deviceAPI) device(w http.ResponseWriter, r *http.Request) (deviceSession, bool) {
	token := requestToken(r)
	if token == "" {
		deviceError(w, errUnauthorized, "check device credential")
		return deviceSession{}, false
	}
	device, err := api.store.credential(r.Context(), token, time.Now())
	switch {
	case errors.Is(err, sql.ErrNoRows) || (err == nil && !allowedPlayer(api.players, device.owner)):
		deviceError(w, errUnauthorized, "check device credential")
		return deviceSession{}, false
	case err != nil:
		log.Print("device API: check device credential failed")
		w.WriteHeader(http.StatusForbidden)
		return deviceSession{}, false
	default:
		return device, true
	}
}

func (api deviceAPI) liveChannels(ctx context.Context, device deviceSession) ([]trackingChannel, channelAccess, error) {
	access := channelAccess{device: device, channels: make(map[string]bool)}
	scope, err := deviceChannels(ctx, api.store.db, device)
	if err != nil || len(scope) == 0 {
		return []trackingChannel{}, access, err
	}
	rooms, err := api.channelsForUser(ctx, device.owner)
	if err != nil {
		return nil, access, err
	}
	result := []trackingChannel{}
	for _, room := range rooms {
		if scope[room.ID] {
			result = append(result, room)
			access.channels[room.ID] = true
		}
	}
	return result, access, nil
}

func (api deviceAPI) characters(w http.ResponseWriter, r *http.Request, device deviceSession) {
	result, err := api.store.characters(r.Context(), device.owner)
	if err != nil {
		apiError(w, "load character catalog")
		return
	}
	if slices.ContainsFunc(result, func(c character) bool { return c.Tracking }) {
		_, access, err := api.liveChannels(r.Context(), device)
		if err != nil {
			apiError(w, "check tracked channels")
			return
		}
		for i := range result {
			if !access.channels[result[i].Channel] {
				result[i].Channel = ""
				result[i].Tracking = false
			}
		}
	}
	writeJSON(w, result)
}

func (api deviceAPI) updateCatalog(w http.ResponseWriter, r *http.Request, device deviceSession) {
	var entries []catalogEntry
	if !readJSON(w, r, &entries, apiBodyLimit) {
		return
	}
	if len(entries) > 100 {
		http.Error(w, "Send up to 100 characters per request", http.StatusBadRequest)
		return
	}
	for i := range entries {
		entry := &entries[i]
		entry.Name = strings.TrimSpace(entry.Name)
		if entry.Key == "" || len(entry.Key) > 128 || strings.IndexFunc(entry.Key, unicode.IsControl) >= 0 || !validCharacterName(entry.Name) {
			http.Error(w, "Invalid character key or display name", http.StatusBadRequest)
			return
		}
	}
	_, access, err := api.liveChannels(r.Context(), device)
	if err != nil {
		apiError(w, "check catalog channel access")
		return
	}
	if err := api.store.updateCatalog(r.Context(), device.owner, entries, &access); err != nil {
		deviceError(w, err, "update character catalog")
		return
	}
	api.refresh()
	w.WriteHeader(http.StatusNoContent)
}

func (api deviceAPI) assignChannel(w http.ResponseWriter, r *http.Request, device deviceSession) {
	var body struct {
		Channel         json.RawMessage `json:"channel_id"`
		ReplacementID   *string         `json:"replace_with_character_id"`
		ExpectedChannel *string         `json:"expected_channel_id"`
	}
	if !readJSON(w, r, &body, apiBodyLimit) {
		return
	}
	var destination *string
	if err := json.Unmarshal(body.Channel, &destination); err != nil || (destination != nil && !validID(*destination)) {
		http.Error(w, "Send a Discord channel ID or null to stop sharing", http.StatusBadRequest)
		return
	}
	channel := ""
	if destination != nil {
		channel = *destination
	}
	id := r.PathValue("id")
	var replacement *characterReplacement
	if body.ReplacementID != nil || body.ExpectedChannel != nil {
		if channel == "" || body.ReplacementID == nil || *body.ReplacementID == "" || *body.ReplacementID == id ||
			body.ExpectedChannel == nil || !validID(*body.ExpectedChannel) {
			http.Error(w, "Send the replacement character ID and both channel IDs", http.StatusBadRequest)
			return
		}
		replacement = &characterReplacement{id: *body.ReplacementID, expectedChannel: *body.ExpectedChannel}
	}
	_, access, err := api.liveChannels(r.Context(), device)
	if err != nil {
		apiError(w, "check channel access")
		return
	}
	if err := api.store.assignChannel(r.Context(), access, id, channel, replacement); err != nil {
		deviceError(w, err, "save character assignment")
		return
	}
	api.refresh()
	w.WriteHeader(http.StatusNoContent)
}

func (api deviceAPI) saveSnapshot(w http.ResponseWriter, r *http.Request, device deviceSession) {
	var snapshot xpSnapshot
	if !readJSON(w, r, &snapshot, apiBodyLimit) {
		return
	}
	now := time.Now()
	if snapshot.SavedAt <= 0 || snapshot.SavedAt > now.Add(5*time.Minute).Unix() ||
		snapshot.Level < 1 || snapshot.XP < 0 || snapshot.MaxXP < 0 || (snapshot.MaxXP > 0 && snapshot.XP > snapshot.MaxXP) {
		http.Error(w, "Invalid XP snapshot", http.StatusBadRequest)
		return
	}
	if (snapshot.AddonVersion != "" && !releaseVersion.MatchString(snapshot.AddonVersion)) ||
		(snapshot.ClientVersion != "" && !releaseVersion.MatchString(snapshot.ClientVersion)) ||
		(snapshot.CaptureEvent != "" && (snapshot.AddonVersion == "" || !playerEvent.MatchString(snapshot.CaptureEvent))) {
		http.Error(w, "Invalid XP snapshot metadata", http.StatusBadRequest)
		return
	}
	_, access, err := api.liveChannels(r.Context(), device)
	if err != nil {
		apiError(w, "check snapshot channel access")
		return
	}
	changed, err := api.store.saveXP(r.Context(), device.owner, r.PathValue("id"), snapshot, time.Now(), &access)
	if err != nil {
		deviceError(w, err, "save XP snapshot")
		return
	}
	if changed {
		api.refresh()
	}
	w.WriteHeader(http.StatusNoContent)
}

func deviceError(w http.ResponseWriter, err error, operation string) {
	switch {
	case errors.Is(err, errUnauthorized):
		w.WriteHeader(http.StatusNotFound)
	case errors.Is(err, errForbidden), errors.Is(err, errUntracked), errors.Is(err, errCharacter):
		w.WriteHeader(http.StatusForbidden)
	case errors.Is(err, errAssignmentChanged):
		http.Error(w, "The sharing row changed or the replacement character is already shared", http.StatusConflict)
	case errors.Is(err, errConflict):
		http.Error(w, "This character is shared to another board. Link that board and move the character in Setup", http.StatusConflict)
	default:
		apiError(w, operation)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, value any, maxBytes int64) bool {
	if message := decodeJSON(w, r, value, maxBytes); message != "" {
		http.Error(w, message, http.StatusBadRequest)
		return false
	}
	return true
}

func decodeJSON(w http.ResponseWriter, r *http.Request, value any, maxBytes int64) string {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return "Invalid request"
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return "Expected a single JSON value"
	}
	return ""
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Print("device API: write response failed")
	}
}

func apiError(w http.ResponseWriter, operation string) {
	log.Printf("device API: %s failed", operation)
	http.Error(w, "Forever XP could not process that request", http.StatusInternalServerError)
}
