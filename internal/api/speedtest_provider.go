package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/aiden0rchad/oonfeewrt/internal/speedtest"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// speedTestProviderView is the owner's provider setting as every reader of
// the speed-test card sees it: the server address is disclosed with each run
// anyway. Error is set when the saved setting cannot be used, and then no
// test can start until an owner saves a provider again; the address is then
// left out, since a setting that failed validation (an edited database or a
// hand-made backup) may hold a password or token in it.
type speedTestProviderView struct {
	Provider  string `json:"provider"`
	ServerURL string `json:"server_url"`
	Revision  int64  `json:"revision"`
	ChangedAt *int64 `json:"changed_at"`
	ChangedBy string `json:"changed_by"`
	Error     string `json:"error,omitempty"`
}

func providerView(setting store.SpeedTestProviderSetting, err error) speedTestProviderView {
	view := speedTestProviderView{Provider: setting.Provider, ServerURL: setting.ServerURL,
		Revision: setting.Revision, ChangedAt: setting.ChangedAt, ChangedBy: setting.ChangedBy}
	if err != nil {
		view.ServerURL = ""
		if view.Provider != speedtest.ProviderCloudflare && view.Provider != speedtest.ProviderLibreSpeed {
			view.Provider = ""
		}
		view.Error = "The saved speed-test provider is not one the controller accepts (for example, a server address " +
			"with a user name or password in it), so it is not shown and no test can run until an Owner chooses a provider again"
	}
	return view
}

// disclosureFor is what is said before a run about the provider's view of
// the controller and the run's effect on the network. Cloudflare is on the
// internet; the owner's LibreSpeed server may be on the local network, where
// it sees the controller's local address and the run loads only the path to
// it, and its results are never compared with the internet plan.
func disclosureFor(provider string) speedTestDisclosure {
	d := speedTestDisclosure{VantagePoint: "controller-host", RouterManagementCalls: false, RouterChanges: false,
		SaturationWarning: "Test traffic follows the controller host's normal route and may temporarily saturate the gateway/WAN.",
		Privacy:           "Test requests and the controller host's public IP are visible to the provider; measurements remain in the controller database and are not submitted to a results endpoint."}
	if provider == speedtest.ProviderLibreSpeedName {
		d.SaturationWarning = "Test traffic follows the controller host's route to the chosen server and may temporarily saturate that path."
		d.Privacy = "Test requests and the address the controller host uses to reach the chosen server are visible to that server; " +
			"measurements remain in the controller database and are not submitted to a results endpoint."
		d.ProviderNote = "This is the Owner's own LibreSpeed server. The test measures the path from the controller host to it: " +
			"a server on this network measures the local network, not the internet connection, so its results are " +
			"never compared with the internet plan or with Cloudflare's."
	}
	return d
}

// speedTestRunner is the runner of the owner's saved provider, read for each
// disclosure and each test. It has no Fleet reference, so it cannot make a
// router call.
func (s *Server) speedTestRunner(ctx context.Context) (speedtest.Runner, error) {
	setting, err := s.Store.SpeedTestProvider(ctx)
	if err != nil {
		return nil, err
	}
	cfg, err := speedtest.HTTPConfigFor(setting.ProviderSetting, s.speedTestNetwork)
	if err != nil {
		return nil, err
	}
	return speedtest.NewHTTPRunner(cfg)
}

// handleSetSpeedTestProvider saves the owner's provider. The store audits
// the change with the write. It runs under the speed-test service's
// Exclusive, so no test starts between the write and the next disclosure
// read; a test already running keeps the provider it started with, and a
// Run pressed under the old disclosure is refused as a changed plan.
func (s *Server) handleSetSpeedTestProvider(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Provider  *string `json:"provider"`
		ServerURL *string `json:"server_url"`
		Revision  *int64  `json:"revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Provider == nil || body.Revision == nil {
		writeErr(w, http.StatusBadRequest, "provider and revision are required")
		return
	}
	next := speedtest.ProviderSetting{Provider: *body.Provider}
	raw := ""
	if body.ServerURL != nil {
		raw = strings.TrimSpace(*body.ServerURL)
	}
	switch next.Provider {
	case speedtest.ProviderCloudflare:
		if raw != "" {
			writeErr(w, http.StatusBadRequest, "Cloudflare takes no server address")
			return
		}
	case speedtest.ProviderLibreSpeed:
		normal, err := speedtest.NormalizeServerURL(raw)
		if errors.Is(err, speedtest.ErrServerHost) {
			writeErr(w, http.StatusBadRequest, "the LibreSpeed server must be on this network or the internet, not a "+
				"loopback (localhost), link-local, cloud-metadata, shared (100.64.0.0/10), documentation or other reserved "+
				"address; enter an internationalised name in its xn-- form")
			return
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, "the LibreSpeed server address must be an http:// or https:// address "+
				"with a host and an optional plain path, without a user name, password, query, fragment or % escape")
			return
		}
		next.ServerURL = normal
	default:
		writeErr(w, http.StatusBadRequest, "provider must be cloudflare or librespeed")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	var saved store.SpeedTestProviderSetting
	var changed bool
	err := s.SpeedTests.Exclusive(func() (err error) {
		saved, changed, err = s.Store.SetSpeedTestProvider(r.Context(), accountActor(sess, r), *body.Revision, next)
		return err
	})
	switch {
	case errors.Is(err, store.ErrSpeedTestProviderChanged):
		writeErr(w, http.StatusConflict, "the speed-test provider was changed since this form was opened; nothing was changed. Review the current provider and try again")
		return
	case errors.Is(err, store.ErrAccountActorInactive) || errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only an enabled owner can change the speed-test provider")
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "could not save the speed-test provider")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		speedTestProviderView
		Changed bool `json:"changed"`
	}{providerView(saved, nil), changed})
}
