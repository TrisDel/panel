package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"panel/internal/broker"
	"panel/internal/broker/proto"
	"panel/internal/httpx"
	"panel/internal/upgrade"
)

/* The upload is unlike anything else this tier handles.
 *
 * Every other request is a few kilobytes of JSON. A release is about
 * 46MB, and two things follow that are worth stating rather than
 * discovering:
 *
 *   - it does not go through the broker's verb protocol, which is JSON
 *     over a unix socket. panel-api writes it to a spool file and the
 *     broker reads a fixed path -- so no verb takes a filename, and none
 *     can be talked into staging an arbitrary file.
 *
 *   - the server's ReadTimeout is 30 seconds, which is right for JSON and
 *     wrong for 46MB over wifi. This handler extends its own deadline
 *     rather than the server's being loosened for every request, because
 *     a slow-read timeout is most of what stops a slowloris.
 */
const uploadDeadline = 10 * time.Minute

func (s *Server) spoolPath() string {
	return filepath.Join(s.cfg.UpgradeDir, "spool", "incoming.tar.gz")
}

// actorOf carries the caller's identity into a verb, the same shape every
// other broker call in this tier uses.
func (s *Server) actorOf(r *http.Request) proto.Actor {
	ctx := r.Context()
	u := httpx.User(ctx)
	return proto.Actor{
		User:       u.Username,
		UserID:     u.ID,
		SessionID:  httpx.Session(ctx).TokenFP[:16],
		RemoteAddr: s.clientIP(r),
		RequestID:  httpx.RequestID(ctx),
	}
}

func (s *Server) handleUpgradeUpload(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	if err := rc.SetReadDeadline(time.Now().Add(uploadDeadline)); err != nil {
		/* Not fatal: on a server without the capability the request just
		 * keeps the shorter timeout, which works on a fast network and
		 * fails clearly on a slow one. */
		s.cfg.Logger.Printf("upload: could not extend the read deadline: %v", err)
	}
	// One at a time with a release fetched from another panel (1.120.0).
	s.release.mu.Lock()
	defer s.release.mu.Unlock()

	/* Written to a temporary name and renamed, so the broker never sees a
	 * half-written upload. It reads a fixed path and cannot tell how far
	 * along a file is. And copied as it comes, to pass on to the panels
	 * this one shares accounts with once it runs here (1.120.0). */
	sp, err := s.openSpooled()
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "spool", err.Error())
		return
	}

	limited := http.MaxBytesReader(w, r.Body, upgrade.MaxRelease+1)
	n, err := io.Copy(sp, limited)
	if err != nil {
		sp.abort()
		/* A truncated upload is the common failure and deserves better
		 * than "internal error" -- it is usually a dropped connection or
		 * a browser tab closed mid-send. */
		httpx.FailHint(w, http.StatusBadRequest, "upload_failed",
			"The upload did not finish.",
			"Usually a dropped connection or a tab closed part-way. Try again.")
		return
	}
	if n > upgrade.MaxRelease {
		sp.abort()
		httpx.FailHint(w, http.StatusRequestEntityTooLarge, "too_large",
			"That file is larger than any panel release.",
			fmt.Sprintf("The limit is %d MB.", int64(upgrade.MaxRelease)>>20))
		return
	}
	if err := sp.finish(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "spool", err.Error())
		return
	}

	// Staged immediately, because an upload nobody has checked is an
	// upload whose problems are found later and further from the cause.
	out, err := s.stageSpooled(upgradeCtx(r), s.actorOf(r))
	if err != nil {
		os.Remove(sp.kep)
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	sp.keep(out, "")
	// The person's own upload: what was fetched from another panel is not what is staged now.
	if was := s.readFetched(); was.Version != "" {
		os.Remove(s.fetchedPath())
	}
	httpx.JSON(w, http.StatusOK, out)
}

/* The Version card's state (1.120.0): the broker's, and what the other
 * panels have -- the release staged here came from one, or one has a
 * newer one this panel did not fetch. */
func (s *Server) handleUpgradeState(w http.ResponseWriter, r *http.Request) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), "core.upgrade.state", map[string]any{}, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	staged := ""
	if st, ok := out["staged"].(map[string]any); ok {
		staged, _ = st["version"].(string)
	}
	if fp := s.fromPanels(r.Context(), staged); len(fp) > 0 {
		out["panels"] = fp
	}
	out["site"] = s.siteView(staged)
	httpx.JSON(w, http.StatusOK, out)
}

func (s *Server) handleUpgradeApply(w http.ResponseWriter, r *http.Request) {
	a := map[string]any{}
	if r.ContentLength > 0 && !httpx.DecodeJSON(w, r, &a) {
		return
	}
	s.forwardLong(w, r, "core.upgrade.apply", a)
}

func (s *Server) handleUpgradeRestart(w http.ResponseWriter, r *http.Request) {
	s.forwardVerb(w, r, "core.upgrade.restart", map[string]any{})
}

func (s *Server) handleUpgradeDiscard(w http.ResponseWriter, r *http.Request) {
	/* A release fetched from another panel and cleared here is turned
	 * down: not fetched again by itself (1.120.0). Asking for it is. */
	if was := s.readFetched(); was.Version != "" && was.Problem == "" {
		was.Declined = true
		s.writeFetched(was)
	}
	s.forwardLong(w, r, "core.upgrade.discard", map[string]any{})
}

func (s *Server) handleUpgradeConfirm(w http.ResponseWriter, r *http.Request) {
	s.forwardLong(w, r, "core.upgrade.confirm", map[string]any{})
}

/* Rolling back at any time, as opposed to reverting an upgrade that is
 * still inside its confirmation window. Separate verb because they are
 * different operations: revert undoes something in progress and does not
 * swap, rollback is deliberate and does. */
func (s *Server) handleUpgradeRollback(w http.ResponseWriter, r *http.Request) {
	s.forwardLong(w, r, "core.upgrade.rollback", map[string]any{})
}

func (s *Server) handleUpgradeRevert(w http.ResponseWriter, r *http.Request) {
	s.forwardLong(w, r, "core.upgrade.revert", map[string]any{})
}

/* upgradeCtx gives an upgrade job the time the installer takes (1.109.1):
 * the broker waits up to ten minutes for it, and a call that gave up at
 * the usual 30 seconds told the operator an install on the Pi had failed
 * while it went on and succeeded. */
func upgradeCtx(r *http.Request) context.Context {
	return broker.WithTimeout(r.Context(), 10*time.Minute)
}

// forwardLong is forwardVerb for an upgrade job: see upgradeCtx.
func (s *Server) forwardLong(w http.ResponseWriter, r *http.Request, verb string, args any) {
	var out map[string]any
	if err := s.cfg.Broker.Call(upgradeCtx(r), verb, args, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// forwardVerb passes a call to the broker and returns what it said.
func (s *Server) forwardVerb(w http.ResponseWriter, r *http.Request, verb string, args any) {
	var out map[string]any
	if err := s.cfg.Broker.Call(r.Context(), verb, args, s.actorOf(r), &out); err != nil {
		httpx.Fail(w, http.StatusBadGateway, "broker", err.Error())
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}
