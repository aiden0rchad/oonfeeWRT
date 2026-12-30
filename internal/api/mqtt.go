package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/aiden0rchad/oonfeewrt/internal/alerts"
	"github.com/aiden0rchad/oonfeewrt/internal/integrations"
	"github.com/aiden0rchad/oonfeewrt/internal/mqttpub"
	"github.com/aiden0rchad/oonfeewrt/internal/store"
)

// mqttDisclosure says, in the form, exactly what the broker receives (D31):
// router and internet state and alert transitions, by number, and nothing
// about any client but a count. Each line is shown as written.
var mqttDisclosure = []string{
	"Each adopted router by number, never by name: its role, functions, status (online, offline, paused or unknown), OpenWrt release number (such as 24.10.0, nothing else the router reports), last-seen time, management mode and the number of wireless clients on it.",
	"The internet connection as the dashboard shows it: the gateway router's number, whether the gateway's probe gets an answer, latency, loss, download and upload rates, and when each was measured.",
	"Each alert as it opens and resolves, by number: the incident, the rule, the router it concerns, its condition, category and urgency, when it started and resolved, the measured value, and when the controller queued it. Rule names are not sent. A client alert says only \"client\", never which client.",
	"To connect, the broker gets the controller's client identifier, the saved username and password, and an \"offline\" message it keeps for the status topic and sends when the connection ends. Test connection logs in with the same username and password under a second identifier and no \"offline\" message; while publishing is off it sends no message, and while it is on it sends one to the test topic saying when it was sent.",
	"No client MAC address, client name or client address is ever sent, and no router name, MAC address or IP address.",
}

// mqttDisclosureCaveats follow the disclosure, one paragraph each: who can
// read the messages, what stays on the broker, and when anything is sent.
var mqttDisclosureCaveats = []string{
	"Anyone the broker allows to subscribe to these topics can read every message described above. The username and password go to the broker only, to log in.",
	"Router and internet states are kept on the broker. A removed router's state is cleared at a later sweep while connected, with no deadline; a new broker or topic prefix leaves the old one's kept states for you to clear there.",
	"Messages are sent at most once: the broker confirms none of them. Nothing is published until you turn publishing on (only Test connection logs in before that); then every router's current state is sent at once, including when each was last seen.",
}

// mqttDiscoveryDisclosure says what Home Assistant discovery adds (D31,
// Phase 20): descriptions of the topics above, and nothing else.
var mqttDiscoveryDisclosure = []string{
	"One kept message for the controller, describing six Home Assistant entities: five read the internet topic (internet reachable, latency, loss, download and upload, each shown as unknown once its measurement is no longer fresh), and Alerts reads the alerts topic as alerts open and resolve.",
	"One kept message for each adopted router, describing its state topic as three entities: status, number of wireless clients and OpenWrt release. A router is named \"oonfeeWRT router\" and its number, never by the name you gave it, and keeps its entities when you rename it. A router removed and later replaced under the same number gets new entities.",
	"Each message carries a random identifier for this controller, made when discovery is first turned on, a router's message also a random identifier made when that router was adopted, and the topic names above. No client MAC address, client name or client address is ever sent, and no router name, MAC address or IP address.",
}

var mqttDiscoveryCaveats = []string{
	"Anyone the broker allows to subscribe to the discovery topic can read these messages. Home Assistant can add these devices when its MQTT discovery is enabled and listening on this prefix.",
	"Discovery messages are kept on the broker, under the discovery prefix, while discovery is on. Removing a router from the fleet, turning discovery off or changing the prefix clears them at a later sweep while publishing is on and connected; while publishing is off they are cleared when it is next turned on. A new broker, or removing the broker connection, leaves them for you to clear on the old broker, as it leaves the router states.",
}

type mqttDiscoveryView struct {
	Enabled       bool   `json:"enabled"`
	Prefix        string `json:"prefix"`
	DefaultPrefix string `json:"default_prefix"`
	Topic         string `json:"topic"`
	// RetainedPrefix is the prefix discovery messages were last announced
	// under and are still recorded as kept on the broker, or empty when none
	// are: what the next connection clears before announcing anew.
	RetainedPrefix string   `json:"retained_prefix"`
	Disclosure     []string `json:"disclosure"`
	Caveats        []string `json:"caveats"`
}

type mqttTopicsView struct {
	Status  string `json:"status"`
	Devices string `json:"devices"`
	WAN     string `json:"wan"`
	Alerts  string `json:"alerts"`
	Test    string `json:"test"`
}

type mqttView struct {
	Configured     bool              `json:"configured"`
	Host           string            `json:"host"`
	Port           int               `json:"port"`
	TLS            bool              `json:"tls"`
	TLSFingerprint string            `json:"tls_fingerprint"`
	Username       string            `json:"username"`
	HasPassword    bool              `json:"has_password"`
	TopicPrefix    string            `json:"topic_prefix"`
	ClientID       string            `json:"client_id"`
	Enabled        bool              `json:"enabled"`
	Revision       int64             `json:"revision"`
	ChangedAt      *int64            `json:"changed_at"`
	ChangedBy      string            `json:"changed_by"`
	Topics         mqttTopicsView    `json:"topics"`
	Status         mqttpub.Status    `json:"status"`
	Disclosure     []string          `json:"disclosure"`
	Caveats        []string          `json:"caveats"`
	DefaultPrefix  string            `json:"default_topic_prefix"`
	Discovery      mqttDiscoveryView `json:"discovery"`
}

func (s *Server) viewMQTT(setting store.MQTTSetting) mqttView {
	v := mqttView{Enabled: setting.Enabled, Revision: setting.Revision, ChangedAt: setting.ChangedAt, ChangedBy: setting.ChangedBy,
		Status: s.MQTT.Status(), Disclosure: mqttDisclosure, Caveats: mqttDisclosureCaveats,
		DefaultPrefix: integrations.DefaultMQTTTopicPrefix}
	prefix := integrations.DefaultMQTTTopicPrefix
	if c := setting.Config; c != nil {
		v.Configured, v.Host, v.Port, v.TLS, v.TLSFingerprint = true, c.Host, c.Port, c.TLS, c.TLSFingerprint
		v.Username, v.HasPassword, v.TopicPrefix, v.ClientID = c.Username, c.Password != "", c.TopicPrefix, c.ClientID
		prefix = c.TopicPrefix
	}
	t := mqttpub.Topics(prefix)
	v.Topics = mqttTopicsView{Status: t.Status, Devices: t.Devices, WAN: t.WAN, Alerts: t.Alerts, Test: t.Test}
	v.Discovery = mqttDiscoveryView{Enabled: setting.Discovery, Prefix: setting.DiscoveryPrefix,
		DefaultPrefix: integrations.DefaultMQTTDiscoveryPrefix, Topic: setting.DiscoveryPrefix + "/device/+/config",
		Disclosure: mqttDiscoveryDisclosure, Caveats: mqttDiscoveryCaveats}
	if len(setting.DiscoveryRetained) > 0 {
		v.Discovery.RetainedPrefix = setting.DiscoveryRetainedPrefix
	}
	return v
}

func (s *Server) handleMQTT(w http.ResponseWriter, r *http.Request) {
	setting, err := s.Store.LoadMQTTSetting(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the MQTT settings could not be read or decrypted")
		return
	}
	writeJSON(w, http.StatusOK, s.viewMQTT(setting))
}

// lockMQTTChange takes mqttChange, or answers 503 and reports false when the
// request ends first. unlockMQTTChange gives it back.
func (s *Server) lockMQTTChange(w http.ResponseWriter, r *http.Request) bool {
	select {
	case s.mqttChange <- struct{}{}:
		return true
	case <-r.Context().Done():
		writeErr(w, http.StatusServiceUnavailable, "the request ended while an earlier MQTT change was being made; nothing was changed")
		return false
	}
}

func (s *Server) unlockMQTTChange() { <-s.mqttChange }

// mqttWriteError answers the store's refusals of an MQTT change.
func mqttWriteError(w http.ResponseWriter, err error, what string) {
	switch {
	case errors.Is(err, store.ErrMQTTCredentialChanged):
		writeCodedErr(w, http.StatusPreconditionRequired, "reauth_required",
			"the password confirmation ran out or the account password changed; confirm it again")
	case errors.Is(err, store.ErrAccountActorInactive), errors.Is(err, store.ErrAccountActorForbidden):
		writeErr(w, http.StatusForbidden, "only an enabled owner can change MQTT publishing")
	case errors.Is(err, store.ErrMQTTNotConfigured):
		writeErr(w, http.StatusConflict, "save a broker before turning publishing on")
	case errors.Is(err, store.ErrMQTTStale):
		writeCodedErr(w, http.StatusConflict, "stale",
			"the MQTT settings changed since this form was opened; nothing was changed. Reload them and try again")
	case errors.Is(err, store.ErrMQTTPasswordRequired):
		writeErr(w, http.StatusBadRequest, "enter the password (or an intentional empty value) when creating a connection or changing its broker, port, TLS, certificate pin or username")
	default:
		writeErr(w, http.StatusInternalServerError, what)
	}
}

// handleSaveMQTT stores the broker connection. Saving publishes nothing and
// keeps publishing on or off as it was. A save that changes something cuts
// every connection made with the old settings before it answers; one that
// changes nothing touches nothing. Like every MQTT change it holds
// mqttChange until then, and not while it writes the answer.
func (s *Server) handleSaveMQTT(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Host           string  `json:"host"`
		Port           int     `json:"port"`
		TLS            bool    `json:"tls"`
		TLSFingerprint string  `json:"tls_fingerprint"`
		Username       string  `json:"username"`
		Password       *string `json:"password"`
		TopicPrefix    string  `json:"topic_prefix"`
		// ExpectedRevision is revision as the form loaded it, 0 when
		// nothing was ever saved: a save from an outdated form is refused.
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if request.ExpectedRevision == nil {
		writeErr(w, http.StatusBadRequest, "expected_revision is required: the revision the settings were opened with, or 0 when none were ever saved")
		return
	}
	config := integrations.MQTTConfig{Host: request.Host, Port: request.Port, TLS: request.TLS,
		TLSFingerprint: request.TLSFingerprint, Username: request.Username, TopicPrefix: request.TopicPrefix}
	if request.Password != nil {
		config.Password = *request.Password
	}
	// The store normalizes again inside its transaction; this answers a bad
	// form with 400 before any password confirmation is consulted.
	check := config
	if err := check.Normalize(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.Store.LoadMQTTSetting(r.Context()); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the saved MQTT settings could not be decrypted; remove them before replacing them")
		return
	}
	if !s.lockMQTTChange(w, r) {
		return
	}
	until, _ := s.sessions.reauthenticatedUntil(sess, s.now())
	setting, changed, err := s.Store.SaveMQTTConfig(r.Context(), accountActor(sess, r), s.sessions.reauthCredential(sess),
		time.Now().Add(until.Sub(s.now())), store.MQTTSave{Config: config, KeepPassword: request.Password == nil,
			ExpectedRevision: *request.ExpectedRevision})
	if err == nil && changed {
		s.MQTT.Revoke(setting.Enabled)
	}
	s.unlockMQTTChange()
	if err != nil {
		mqttWriteError(w, err, "the MQTT settings could not be encrypted, saved or audited")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		mqttView
		Changed bool `json:"changed"`
	}{s.viewMQTT(setting), changed})
}

// handleDeleteMQTT removes the broker connection, which stops publishing.
// Every connection to the broker is cut before it answers.
func (s *Server) handleDeleteMQTT(w http.ResponseWriter, r *http.Request) {
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	if !s.lockMQTTChange(w, r) {
		return
	}
	deleted, err := s.Store.DeleteMQTTConfig(r.Context(), accountActor(sess, r))
	if err == nil && deleted {
		s.MQTT.Revoke(false)
	}
	s.unlockMQTTChange()
	if err != nil {
		mqttWriteError(w, err, "the MQTT settings could not be removed or audited")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": deleted})
}

// handleSetMQTTEnabled turns publishing on or off. The change and its audit
// record commit together; a request that changes nothing writes nothing and
// says so in changed. Turning it on needs expected_revision, the revision the
// confirmation was shown for, and is refused as stale if the settings moved
// since. Turning it off needs nothing more and is never refused as stale.
// Either change cuts every connection made under the old setting before it
// answers.
func (s *Server) handleSetMQTTEnabled(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled          *bool  `json:"enabled"`
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled is required")
		return
	}
	if *body.Enabled && body.ExpectedRevision == nil {
		writeErr(w, http.StatusBadRequest, "expected_revision is required to turn publishing on: the revision the settings were shown with")
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	until, recent := s.sessions.reauthenticatedUntil(sess, s.now())
	if *body.Enabled && !recent {
		writeCodedErr(w, http.StatusPreconditionRequired, "reauth_required", "recent password confirmation is required")
		return
	}
	var expected int64
	if body.ExpectedRevision != nil {
		expected = *body.ExpectedRevision
	}
	if !s.lockMQTTChange(w, r) {
		return
	}
	setting, changed, err := s.Store.SetMQTTEnabled(r.Context(), accountActor(sess, r),
		s.sessions.reauthCredential(sess), time.Now().Add(until.Sub(s.now())), *body.Enabled, expected)
	if err == nil && changed {
		s.MQTT.Revoke(*body.Enabled)
	}
	s.unlockMQTTChange()
	if err != nil {
		mqttWriteError(w, err, "the MQTT publishing setting could not be saved or audited")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		mqttView
		Changed bool `json:"changed"`
	}{s.viewMQTT(setting), changed})
}

// handleSetMQTTDiscovery turns Home Assistant discovery on or off and sets
// its prefix, each change with its audit record. Turning it on or changing
// the prefix needs expected_revision, the revision the confirmation was
// shown for, and is refused as stale if the settings moved since; turning
// it off alone is never refused as stale. A change cuts every connection
// made under the old setting before it answers, keeping queued alerts; the
// next connection clears what the old setting announced.
func (s *Server) handleSetMQTTDiscovery(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Enabled          *bool   `json:"enabled"`
		Prefix           *string `json:"prefix"`
		ExpectedRevision *int64  `json:"expected_revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.Enabled == nil || body.Prefix == nil {
		writeErr(w, http.StatusBadRequest, "enabled and prefix are required")
		return
	}
	if _, err := integrations.NormalizeMQTTDiscoveryPrefix(*body.Prefix); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	sess, ok := sessionFrom(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "not signed in")
		return
	}
	var expected int64
	if body.ExpectedRevision != nil {
		expected = *body.ExpectedRevision
	}
	if !s.lockMQTTChange(w, r) {
		return
	}
	until, _ := s.sessions.reauthenticatedUntil(sess, s.now())
	setting, changed, err := s.Store.SetMQTTDiscovery(r.Context(), accountActor(sess, r),
		s.sessions.reauthCredential(sess), time.Now().Add(until.Sub(s.now())),
		store.MQTTDiscoveryChange{Enabled: *body.Enabled, Prefix: *body.Prefix, ExpectedRevision: expected})
	if err == nil && changed {
		s.MQTT.Reload(setting.Enabled)
	}
	s.unlockMQTTChange()
	if err != nil {
		if errors.Is(err, store.ErrMQTTNotConfigured) {
			writeErr(w, http.StatusConflict, "save a broker before turning discovery on or changing its prefix")
			return
		}
		mqttWriteError(w, err, "the MQTT discovery setting could not be saved or audited")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		mqttView
		Changed bool `json:"changed"`
	}{s.viewMQTT(setting), changed})
}

// handleMQTTTest connects to the saved broker with its own client
// identifier. While publishing is on it sends one message to the test topic;
// while it is off it sends nothing, only logs in and disconnects. It needs
// expected_revision, the revision the form shows, and refuses as stale,
// before any broker contact, a form opened on other settings. A change to
// the settings, or shutdown, cuts it at once.
func (s *Server) handleMQTTTest(w http.ResponseWriter, r *http.Request) {
	if s.MQTT == nil {
		writeErr(w, http.StatusServiceUnavailable, "MQTT tests are unavailable")
		return
	}
	var body struct {
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if body.ExpectedRevision == nil {
		writeErr(w, http.StatusBadRequest, "expected_revision is required: the revision the settings were shown with")
		return
	}
	// Read before the setting: a change committed after the read revokes
	// this generation, and the test sends nothing.
	gen := s.MQTT.Generation()
	setting, err := s.Store.LoadMQTTSetting(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "the MQTT settings could not be read or decrypted")
		return
	}
	if setting.Config == nil {
		writeErr(w, http.StatusConflict, "save a broker before testing it")
		return
	}
	if setting.Revision != *body.ExpectedRevision {
		writeCodedErr(w, http.StatusConflict, "stale",
			"the MQTT settings changed since this form was opened; nothing was tested. Reload them and try again")
		return
	}
	select {
	case s.mqttTests <- struct{}{}:
		defer func() { <-s.mqttTests }()
	default:
		writeErr(w, http.StatusTooManyRequests, "a broker test is already running")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.MQTT.Test(ctx, gen, *setting.Config, setting.Enabled))
}

// mqttDevices is the adopted routers' states as published: the Devices
// list's status, by number, without name, MAC, host, firmware text or
// anything about a client but a count.
func (s *Server) mqttDevices(ctx context.Context, q mqttpub.DeviceQuery) ([]mqttpub.Device, error) {
	var devices []*store.Device
	var err error
	if q.IDs != nil {
		devices, err = s.Store.AdoptedDevicesWithIDs(ctx, q.IDs)
	} else {
		devices, err = s.Store.AdoptedDevicesAfter(ctx, q.AfterID, q.Limit)
	}
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]mqttpub.Device, 0, len(devices))
	for _, d := range devices {
		v := s.viewDevice(d, now)
		device := mqttpub.Device{ID: v.ID, Role: v.Role, Functions: v.Functions, Status: v.Status,
			FirmwareVersion: mqttpub.FirmwareVersion(d.FWRelease), LastSeen: v.LastSeen, ManagementMode: v.ManagementMode,
			DiscoveryToken: d.DiscoveryToken}
		if v.Vitals != nil && v.Status == "online" {
			device.WirelessClients = v.Vitals.Clients
		}
		out = append(out, device)
	}
	return out, nil
}

// mqttWAN is the dashboard's internet state as published: the gateway by
// number and the newest stored measurements. It reads only what the
// controller already holds; it makes no router call.
func (s *Server) mqttWAN(ctx context.Context) (mqttpub.WAN, error) {
	devices, err := s.Store.Devices(ctx)
	if err != nil {
		return mqttpub.WAN{}, err
	}
	now := s.now()
	_, gateway := s.dashboardGatewayTopology(ctx, devices, now)
	wan := s.dashboardWANTelemetry(ctx, gateway, now)
	metric := func(m dashboardMetric) mqttpub.WANMetric {
		return mqttpub.WANMetric{Status: m.Status, Value: m.Value, AsOf: m.AsOf}
	}
	out := mqttpub.WAN{Freshness: wan.Freshness, AsOf: wan.AsOf,
		Reachable: metric(wan.Metrics.Reachable), LatencyMS: metric(wan.Metrics.Latency), LossPct: metric(wan.Metrics.Loss),
		DownloadBps: metric(wan.Metrics.Download), UploadBps: metric(wan.Metrics.Upload)}
	if gateway != nil {
		id := gateway.DeviceID
		out.GatewayDeviceID = &id
	}
	return out, nil
}

// mqttAlerts is each incident transition as published, with the webhook's
// event names, "firing" and "resolved", by number and fixed label only. Rule
// names and router names are the owner's words, which can name a client, so
// neither is sent; a client rule names no device either.
func mqttAlerts(incidents []alerts.Incident, now time.Time) []mqttpub.Alert {
	out := make([]mqttpub.Alert, 0, len(incidents))
	for _, incident := range incidents {
		item := mqttpub.Alert{Event: "firing", IncidentID: incident.ID, RuleID: incident.RuleID,
			Condition: incident.Condition, Category: incident.Category, Urgency: incident.Urgency,
			StartedAt: incident.StartedAt, ResolvedAt: incident.ResolvedAt, Value: incident.Value, At: now.Unix()}
		if incident.State != "firing" {
			item.Event = "resolved"
		}
		if incident.Condition == alerts.ClientOffline || incident.Category == alerts.CategoryClient {
			item.Subject = "client"
		} else {
			item.Subject, item.DeviceID = mcpAlertSubject(incident.Condition, incident.Category, incident.DeviceID)
		}
		out = append(out, item)
	}
	return out
}
