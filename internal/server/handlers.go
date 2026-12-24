package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kevintcoughlin/lazydeck/internal/audit"
	"github.com/kevintcoughlin/lazydeck/internal/client"
	"github.com/kevintcoughlin/lazydeck/internal/jobs"
)

// Operation-specific job deadlines, matching the TUI's own constants
// (internal/tui/tui.go) rather than internal/client's 60s fallback timeout,
// which only exists for callers that don't set a deadline of their own.
const (
	deployTimeout   = 10 * time.Minute
	logsSyncTimeout = 2 * time.Minute
	// launchTimeout covers uv startup, the SSH connection and
	// steam-devkit-rpc's own 5 s wait for the Steam client's answer.
	launchTimeout = 1 * time.Minute
)

// maxDiscoverTimeoutSeconds bounds a caller-supplied discover timeout so a
// request can't ask this process to hang around browsing mDNS indefinitely
// (or hand a negative/absurdly large value down to time.Duration, which a
// bare float64->Duration conversion would accept without complaint).
const maxDiscoverTimeoutSeconds = 300

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "api_version": APIVersion})
}

// capabilities tells a client what this server can do without it having to
// probe individual endpoints and infer support from a 404/501. launch goes
// through Valve's own steam-devkit-rpc run-game, the path Valve's devkit
// client uses for its Start button. stop is intentionally hardcoded false:
// the devkit protocol has no stop primitive, so players stop a title from the
// device's Steam UI. See docs/DEVICE_LAUNCH.md.
type capabilitiesResponse struct {
	APIVersion string          `json:"api_version"`
	Operations map[string]bool `json:"operations"`
}

func (s *Server) handleCapabilities(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, capabilitiesResponse{
		APIVersion: APIVersion,
		Operations: map[string]bool{
			"discover":  true,
			"pair":      true,
			"status":    true,
			"games":     true,
			"deploy":    true,
			"logs_sync": true,
			"launch":    true,
			"stop":      false,
		},
	})
}

type deviceResponse struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Login   string `json:"login,omitempty"`
}

func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	devices := make([]deviceResponse, 0, len(s.cfg.Devices))
	for _, d := range s.cfg.Devices {
		if !p.allowsDevice(d.Name) {
			continue // a device-scoped key sees only its own devices
		}
		devices = append(devices, deviceResponse{ID: d.Name, Machine: d.Machine, Login: d.Login})
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": devices})
}

type discoverRequest struct {
	TimeoutSeconds float64 `json:"timeout_seconds"`
}

func (s *Server) handleDiscover(w http.ResponseWriter, r *http.Request) {
	var req discoverRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > maxDiscoverTimeoutSeconds {
		writeError(w, "invalid-input", fmt.Sprintf("timeout_seconds must be between 0 and %d", maxDiscoverTimeoutSeconds))
		return
	}
	timeout := 5 * time.Second
	if req.TimeoutSeconds > 0 {
		timeout = time.Duration(req.TimeoutSeconds * float64(time.Second))
	}

	found, err := s.client.Discover(r.Context(), timeout)
	if err != nil {
		writeClientError(w, err)
		return
	}
	if found == nil {
		found = []client.DiscoveredDevice{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": found})
}

func (s *Server) handlePair(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	if err := s.client.Register(r.Context(), d.Machine); err != nil {
		writeClientError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": d.Name, "paired": true})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	status, err := s.client.Status(r.Context(), d.Machine, d.Login)
	if err != nil {
		writeClientError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": d.Name, "status": status.Raw})
}

func (s *Server) handleGames(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	games, err := s.client.ListGames(r.Context(), d.Machine, d.Login)
	if err != nil {
		writeClientError(w, err)
		return
	}
	if games == nil {
		games = []any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"games": games})
}

// gameIDPattern matches the game_id values this API accepts: it must start
// with an alphanumeric character (never '-', which cli.py's argparse could
// mistake for a flag) and stay within a sane length, ruling out control
// characters, whitespace, path separators, and the pathological inputs a
// naive non-empty check would let through all the way to an accepted 202
// before the async job later reports invalid-input.
var gameIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func validateGameID(id string) error {
	if !gameIDPattern.MatchString(id) {
		return errors.New("game_id must start with a letter or digit and contain only letters, digits, '.', '_', or '-' (max 128 characters)")
	}
	return nil
}

// validateDeployGameID applies validateGameID's rules plus one more that's
// specific to deploy and launch: real-hardware testing found that a '-'
// *anywhere* in game_id (not just a leading one, which validateGameID
// already rejects) makes the remote Steam client reject shortcut
// registration with a generic "missing/invalid arguments" error. That
// happens in steam-client-create-shortcut, part of Valve's own on-device
// devkit-utils (not vendored in this repo, so it can't be patched here) —
// see docs/DEVICE_LAUNCH.md's "Known caveat" section for how this was
// diagnosed. list-games/delete/sync-logs don't go through that
// shortcut-creation step, so they keep allowing '-' via validateGameID.
// launch hands the same name to the same Steam client, and a title with a
// '-' can't have been deployed through this API, so it uses this check
// too. Other punctuation crosses the same unescaped remote query string but
// hasn't been confirmed to fail against real hardware, so it isn't rejected
// here without evidence.
func validateDeployGameID(id string) error {
	if err := validateGameID(id); err != nil {
		return err
	}
	if strings.Contains(id, "-") {
		return errors.New("game_id must not contain '-' for deploy or launch: the remote Steam client's shortcut-registration protocol rejects it with a generic \"missing/invalid arguments\" error (see docs/DEVICE_LAUNCH.md)")
	}
	return nil
}

// validateDirectory requires an absolute path. internal/client's run()
// invokes cli.py with cmd.Dir set to the bundled Python runtime's directory
// (see internal/client/client.go), not this process's working directory or
// the caller's, so a relative path here would resolve somewhere the API
// caller never intended.
func validateDirectory(dir string) error {
	if !filepath.IsAbs(dir) {
		return errors.New("directory must be an absolute path")
	}
	return nil
}

type deployRequest struct {
	GameID           string   `json:"game_id"`
	Directory        string   `json:"directory"`
	DeleteExtraneous bool     `json:"delete_extraneous"`
	Argv             []string `json:"argv,omitempty"`
}

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	var req deployRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}
	if err := validateDeployGameID(req.GameID); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}
	if err := validateDirectory(req.Directory); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}

	annotateAudit(r, func(e *audit.Entry) { e.GameID, e.Directory = req.GameID, req.Directory })
	job, err := s.jobs.SubmitAs(principalFrom(r.Context()).jobActor(), d.Name, "deploy", func(ctx context.Context, report func(string)) error {
		ctx, cancel := context.WithTimeout(ctx, deployTimeout)
		defer cancel()
		report("deploying to " + d.Name)
		return s.client.Deploy(ctx, d.Machine, d.Login, req.GameID, req.Directory, req.DeleteExtraneous, req.Argv)
	})
	if err != nil {
		writeSubmitError(w, err)
		return
	}
	annotateAudit(r, func(e *audit.Entry) { e.JobID = job.ID })
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job.Snapshot()})
}

// logsSyncRequest's GameID is accepted for forward compatibility but
// currently unused: the vendored devkit_client.sync_logs (see
// python/vendor/devkit_client/__init__.py) always pulls the complete
// ~/.local/share/Steam/logs and minidump directories regardless of any
// game name, so this operation cannot filter by title yet. It is therefore
// optional here rather than required, unlike deploy's game_id.
type logsSyncRequest struct {
	GameID    string `json:"game_id"`
	Directory string `json:"directory"`
}

func (s *Server) handleLogsSync(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	var req logsSyncRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}
	if req.GameID != "" {
		if err := validateGameID(req.GameID); err != nil {
			writeError(w, "invalid-input", err.Error())
			return
		}
	}
	if err := validateDirectory(req.Directory); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}

	annotateAudit(r, func(e *audit.Entry) { e.GameID, e.Directory = req.GameID, req.Directory })
	job, err := s.jobs.SubmitAs(principalFrom(r.Context()).jobActor(), d.Name, "logs-sync", func(ctx context.Context, report func(string)) error {
		ctx, cancel := context.WithTimeout(ctx, logsSyncTimeout)
		defer cancel()
		report("syncing logs from " + d.Name)
		return s.client.SyncLogs(ctx, d.Machine, d.Login, req.GameID, req.Directory)
	})
	if err != nil {
		writeSubmitError(w, err)
		return
	}
	annotateAudit(r, func(e *audit.Entry) { e.JobID = job.ID })
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job.Snapshot()})
}

// handleLaunch starts a deployed title as a short job: python/cli.py's
// cmd_launch runs Valve's steam-devkit-rpc run-game on the device, which
// returns once the Steam client accepts or refuses the request (or after
// its 5 s wait), so the job finishes then, not when the title exits. The
// request has no body; the title is the {gameID} path segment.
func (s *Server) handleLaunch(w http.ResponseWriter, r *http.Request) {
	d, ok := s.deviceOr404(w, r)
	if !ok {
		return
	}
	gameID := r.PathValue("gameID")
	if err := validateDeployGameID(gameID); err != nil {
		writeError(w, "invalid-input", err.Error())
		return
	}

	annotateAudit(r, func(e *audit.Entry) { e.GameID = gameID })
	job, err := s.jobs.SubmitAs(principalFrom(r.Context()).jobActor(), d.Name, "launch", func(ctx context.Context, report func(string)) error {
		ctx, cancel := context.WithTimeout(ctx, launchTimeout)
		defer cancel()
		report("launching " + gameID + " on " + d.Name)
		return s.client.Launch(ctx, d.Machine, d.Login, gameID)
	})
	if err != nil {
		writeSubmitError(w, err)
		return
	}
	annotateAudit(r, func(e *audit.Entry) { e.JobID = job.ID })
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job.Snapshot()})
}

// handleStop is a capability-gated stub: /v1/capabilities reports stop as
// unsupported (see handleCapabilities), and this returns the same
// "unsupported" error rather than a generic 404. Valve's devkit protocol
// has no stop verb, and killing processes over SSH could hit the wrong one,
// so this is an intentional supported-surface boundary.
func (s *Server) handleStop(w http.ResponseWriter, r *http.Request) {
	writeErrorStatus(w, http.StatusNotImplemented, "unsupported", "remote stop is not supported by the SteamOS devkit protocol; stop the title from the device's Steam UI")
}

// visibleJob looks up a job by id, treating a job on a device a
// device-scoped API key can't use as not found, so such a key can't watch
// another device's deploys by guessing job ids.
func (s *Server) visibleJob(r *http.Request) (*jobs.Job, error) {
	job, err := s.jobs.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if !principalFrom(r.Context()).allowsDevice(job.DeviceID) {
		return nil, jobs.ErrNotFound
	}
	return job, nil
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	job, err := s.visibleJob(r)
	if err != nil {
		writeError(w, "not-found", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job.Snapshot()})
}

// handleCancelJob cancels a job. An API key may cancel only jobs it
// started, so one CI pipeline's key can't abort another team member's
// deploy; the session token (the local user who runs serve) may cancel any.
func (s *Server) handleCancelJob(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	annotateAudit(r, func(e *audit.Entry) { e.JobID = id })
	existing, err := s.visibleJob(r)
	if err != nil {
		writeError(w, "not-found", err.Error())
		return
	}
	annotateAudit(r, func(e *audit.Entry) { e.Device = existing.DeviceID })
	if p := principalFrom(r.Context()); p.kind != audit.ActorSession && existing.Actor != p.jobActor() {
		writeError(w, "forbidden", "API keys can only cancel jobs they started")
		return
	}
	job, err := s.jobs.Cancel(id)
	if err != nil {
		writeError(w, "not-found", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job": job.Snapshot()})
}

// handleJobEvents streams a job's event history and subsequent updates as
// Server-Sent Events, chosen over WebSocket because job progress is
// strictly server->client (see package doc); this needs nothing beyond
// net/http on the server and a plain EventSource/HTTPClient stream reader
// on the Godot/Unity side.
func (s *Server) handleJobEvents(w http.ResponseWriter, r *http.Request) {
	job, err := s.visibleJob(r)
	if err != nil {
		writeError(w, "not-found", err.Error())
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, "internal", "streaming is not supported by this response writer")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	after := 0
	for {
		events, wait := job.EventsSince(after)
		for _, e := range events {
			if err := writeSSEEvent(w, e); err != nil {
				return
			}
			after = e.Seq
		}
		flusher.Flush()

		if wait == nil {
			return // job is terminal and every event has been sent
		}
		select {
		case <-wait:
		case <-r.Context().Done():
			return
		}
	}
}

func writeSSEEvent(w http.ResponseWriter, e jobs.Event) error {
	data, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: job\ndata: %s\n\n", data)
	return err
}

// maxRequestBodyBytes bounds every request body this API decodes. These
// requests are all small, fixed-shape JSON objects; there is no legitimate
// case for a multi-megabyte body, so this is generous headroom against an
// authenticated-but-misbehaving local client rather than a tight limit.
const maxRequestBodyBytes = 1 << 20 // 1 MiB

// decodeJSONBody decodes a single JSON value from the request body,
// tolerating an empty body as a zero-value v (several requests, like
// discover, have every field optional). It bounds the body size and
// rejects anything beyond that one JSON value — concatenated JSON or other
// trailing non-whitespace data — so a request can't be accepted on the
// strength of a valid-looking prefix while carrying unexamined extra data.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return fmt.Errorf("decoding request body: %w", err)
	}
	// Decoder.More is false before a closing '}' or ']', so it would let
	// a stray closer through; only a clean EOF means nothing follows.
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain a single JSON value")
	}
	return nil
}

// writeClientError translates an internal/client error into the API's
// typed error envelope. A *client.CLIError's Message is already curated by
// cli.py for the "error" field of its JSON envelope, so it's safe to pass
// through; anything else (a failed `uv run` invocation, malformed cli.py
// output) can carry raw subprocess stdout/stderr — potentially SSH paths,
// hostnames, or other process output — so that case is logged locally and
// replaced with a stable, generic message instead of being echoed back.
func writeClientError(w http.ResponseWriter, err error) {
	var cliErr *client.CLIError
	if errors.As(err, &cliErr) {
		writeError(w, cliErr.Kind, cliErr.Message)
		return
	}
	log.Printf("devkit operation failed with an unclassified error: %v", err)
	writeError(w, "unknown", "the devkit operation failed unexpectedly; see the lazydeck serve process log for details")
}

func writeSubmitError(w http.ResponseWriter, err error) {
	if errors.Is(err, jobs.ErrDeviceBusy) {
		writeError(w, "device-busy", err.Error())
		return
	}
	writeError(w, "internal", err.Error())
}
