package control

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

func TestSettingsCanBeReadChangedAndAreValidated(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	const path = "/api/v1/channels/dev/settings"

	read := func() int {
		rec := do(t, s, http.MethodGet, path, testToken, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET settings: %d %s", rec.Code, rec.Body)
		}
		var out struct {
			OutageLimitMinutes int `json:"outageLimitMinutes"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.OutageLimitMinutes
	}
	if got := read(); got != 10 {
		t.Fatalf("the default outage limit is %d minutes, want 10", got)
	}
	if rec := do(t, s, http.MethodPut, path, testToken, `{"outageLimitMinutes":25}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT settings: %d %s", rec.Code, rec.Body)
	}
	if got := read(); got != 25 {
		t.Fatalf("after changing it: %d, want 25", got)
	}
	for _, bad := range []string{`{"outageLimitMinutes":4}`, `{"outageLimitMinutes":45}`, `{"outageLimitMinutes":-5}`, `{"outageLimit":10}`, `{"outageLimitMinutes":"10"}`} {
		rec := do(t, s, http.MethodPut, path, testToken, bad)
		if rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
			t.Errorf("%s: got %d %s, want 400 invalid_request", bad, rec.Code, rec.Body)
		}
	}
	if got := read(); got != 25 {
		t.Fatalf("a refused change altered the setting: %d", got)
	}
	if rec := do(t, s, http.MethodGet, path, "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("settings without a credential: %d", rec.Code)
	}
}

func TestAddingTimeWithoutAnOutageIsRefusedWithACode(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodPost, "/api/v1/channels/dev/output/add-time", testToken, "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if p := problemOf(t, rec); p.Code != codeNotInOutage {
		t.Fatalf("code %q, want %q", p.Code, codeNotInOutage)
	}
}

func TestStatusReportsNoOutageWhileTheInputIsFine(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["outage"]) != "null" {
		t.Fatalf(`"outage" is %s, want null (present, and null when there is no outage)`, raw["outage"])
	}
}

func TestFrameLossSettingDefaultsChangesAndIsValidated(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	const path = "/api/v1/channels/dev/settings"
	read := func() (outage, loss int) {
		rec := do(t, s, http.MethodGet, path, testToken, "")
		var out struct {
			OutageLimitMinutes int `json:"outageLimitMinutes"`
			FrameLossPercent   int `json:"frameLossPercent"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.OutageLimitMinutes, out.FrameLossPercent
	}
	if _, loss := read(); loss != 60 {
		t.Fatalf("the default frame loss limit is %d%%, want 60", loss)
	}
	if rec := do(t, s, http.MethodPut, path, testToken, `{"outageLimitMinutes":15,"frameLossPercent":45}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	if outage, loss := read(); outage != 15 || loss != 45 {
		t.Fatalf("after saving: %d min, %d%%", outage, loss)
	}
	if rec := do(t, s, http.MethodPut, path, testToken, `{"outageLimitMinutes":15,"frameLossPercent":100}`); rec.Code != http.StatusOK {
		t.Fatalf("outages only: %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"frameLossPercent":5}`, `{"frameLossPercent":101}`, `{"frameLossPercent":-1}`, `{"frameLossPercent":"60"}`} {
		rec := do(t, s, http.MethodPut, path, testToken, bad)
		if rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
			t.Errorf("%s: got %d %s, want 400 invalid_request", bad, rec.Code, rec.Body)
		}
	}
	// A PUT replaces everything: leaving one out puts it back to its default.
	if rec := do(t, s, http.MethodPut, path, testToken, `{"outageLimitMinutes":20}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d", rec.Code)
	}
	if outage, loss := read(); outage != 20 || loss != 60 {
		t.Fatalf("a PUT without frameLossPercent: %d min, %d%%, want 20 and the default 60", outage, loss)
	}
}

func TestStatusCarriesTheMissingFramesFields(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	rec := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "")
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["inputLossy"]) != "false" || string(raw["inputMissingPercent"]) != "null" {
		t.Fatalf("inputLossy=%s inputMissingPercent=%s; want false and null while nothing is connected", raw["inputLossy"], raw["inputMissingPercent"])
	}
}

func TestTestBroadcastIsOnByDefaultAndGoingLiveIsAChoice(t *testing.T) {
	s, _ := newTestServer(t, publish.ModePublic) // a relay set up for public broadcasts
	const settings = "/api/v1/channels/dev/settings"
	modeShown := func() string {
		rec := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "")
		var out struct {
			Mode       string `json:"mode"`
			ModeChoice bool   `json:"modeChoice"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.ModeChoice {
			t.Fatalf("channel info: %s (modeChoice=%v, %v)", rec.Body, out.ModeChoice, err)
		}
		return out.Mode
	}
	var got struct {
		TestBroadcast *bool `json:"testBroadcast"`
	}
	rec := do(t, s, http.MethodGet, settings, testToken, "")
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.TestBroadcast == nil || !*got.TestBroadcast {
		t.Fatalf("Test Broadcast should be on by default: %s", rec.Body)
	}
	if m := modeShown(); m != "private-test" {
		t.Fatalf("mode with Test Broadcast on = %q, want private-test (never public by accident)", m)
	}
	if rec := do(t, s, http.MethodPut, settings, testToken, `{"testBroadcast":false}`); rec.Code != http.StatusOK {
		t.Fatalf("turning it off: %d %s", rec.Code, rec.Body)
	}
	if m := modeShown(); m != "public" {
		t.Fatalf("mode with Test Broadcast off = %q, want public", m)
	}
	// Leaving it out of a PUT puts it back to the safe default.
	if rec := do(t, s, http.MethodPut, settings, testToken, `{"outageLimitMinutes":10}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d", rec.Code)
	}
	if m := modeShown(); m != "private-test" {
		t.Fatalf("after a PUT without testBroadcast the mode is %q, want private-test", m)
	}
}

func TestTestBroadcastCannotBeTurnedOffWhereTheRelayAllowsOnlyTests(t *testing.T) {
	for _, mode := range []publish.Mode{publish.ModeLocal, publish.ModePrivateTest} {
		s, _ := newTestServer(t, mode)
		rec := do(t, s, http.MethodPut, "/api/v1/channels/dev/settings", testToken, `{"testBroadcast":false}`)
		if rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
			t.Errorf("%s: got %d %s, want 400 invalid_request", mode, rec.Code, rec.Body)
		}
		info := do(t, s, http.MethodGet, "/api/v1/channels/dev", testToken, "").Body.String()
		if !strings.Contains(info, `"modeChoice":false`) || !strings.Contains(info, `"mode":"`+string(mode)+`"`) {
			t.Errorf("%s: channel info %s", mode, info)
		}
	}
}

func TestTheBufferCanBeChosenFromZeroUpAndIsValidated(t *testing.T) {
	s, _ := newTestServer(t, publish.ModeLocal)
	const path = "/api/v1/channels/dev/settings"
	buffer := func() (int, bool) {
		rec := do(t, s, http.MethodGet, path, testToken, "")
		var out struct {
			BufferMs *int `json:"bufferMs"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.BufferMs == nil {
			t.Fatalf("GET settings: %s (%v)", rec.Body, err)
		}
		return *out.BufferMs, true
	}
	if ms, _ := buffer(); ms != 2000 {
		t.Fatalf("the default buffer is %d ms, want the configured 2000", ms)
	}
	if rec := do(t, s, http.MethodPut, path, testToken, `{"bufferMs":0}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT buffer 0: %d %s", rec.Code, rec.Body)
	}
	if ms, _ := buffer(); ms != 0 {
		t.Fatalf("after choosing no buffer: %d ms", ms)
	}
	status := do(t, s, http.MethodGet, "/api/v1/channels/dev/status", testToken, "").Body.String()
	if !strings.Contains(status, `"delayBudgetMs":0`) {
		t.Fatalf("the status still shows the old buffer: %s", status)
	}
	if rec := do(t, s, http.MethodPut, path, testToken, `{"bufferMs":10000}`); rec.Code != http.StatusOK {
		t.Fatalf("PUT buffer 10000: %d", rec.Code)
	}
	for _, bad := range []string{`{"bufferMs":-1}`, `{"bufferMs":10001}`, `{"bufferMs":"2000"}`, `{"bufferMs":1.5}`} {
		rec := do(t, s, http.MethodPut, path, testToken, bad)
		if rec.Code != http.StatusBadRequest || problemOf(t, rec).Code != codeInvalidRequest {
			t.Errorf("%s: got %d %s, want 400 invalid_request", bad, rec.Code, rec.Body)
		}
	}
	// Leaving it out puts it back to the default.
	if rec := do(t, s, http.MethodPut, path, testToken, `{"outageLimitMinutes":10}`); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if ms, _ := buffer(); ms != 2000 {
		t.Fatalf("a PUT without bufferMs left %d ms, want the default 2000", ms)
	}
}
