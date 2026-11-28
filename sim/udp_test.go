package sim

import (
	"strings"
	"testing"

	"go.escoza.com/mangosim/diag"
)

// scanGuest: UDP in the guest's own module is refused unless allowed; UDP in a
// dependency only is a warning and is marked "deps"; the header field says so.
func TestScanGuestUDPPolicy(t *testing.T) {
	t.Chdir("../diag/testdata")
	_, _, err := Scenario{Guest: "./fixtures/udp"}.scanGuest()
	// The refusal's doc link is the page's URL, which resolves with no checkout.
	if err == nil || !strings.Contains(err.Error(), "calls UDP APIs in its own module") || !strings.Contains(err.Error(), "udp.go:6") || !strings.Contains(err.Error(), "; see "+diag.DocsURL+"#udp") {
		t.Fatalf("own UDP not refused: %v", err)
	}
	// Its way out is said in plain words: the two APIs, and no internal
	// milestone code.
	const hint = "Use simnet.ListenPacket (UDP between simulated nodes) or TCP through simnet"
	if e := err.Error(); !strings.Contains(e, hint) || milestoneCode.MatchString(e) {
		t.Errorf("refusal lacks %q, or holds a milestone code:\n%s", hint, e)
	}
	w, udp, err := Scenario{Guest: "./fixtures/udp", AllowUDP: true}.scanGuest()
	if err != nil || udp != "guest" || !strings.Contains(w, "[udp]") {
		t.Fatalf("AllowUDP: %q %q %v", w, udp, err)
	}
	t.Setenv("MANGOSIM_ALLOW_UDP", "1")
	if _, udp, err := (Scenario{Guest: "./fixtures/udp"}).scanGuest(); err != nil || udp != "guest" {
		t.Fatalf("MANGOSIM_ALLOW_UDP: %q %v", udp, err)
	}
	t.Chdir("udpapp")
	w, udp, err = Scenario{Guest: "."}.scanGuest()
	if err != nil || udp != "deps" || !strings.Contains(w, "[udp] udpdep") {
		t.Fatalf("dependency UDP must warn, not refuse: %q %q %v", w, udp, err)
	}
	t.Chdir("../fixtures/clean")
	if w, udp, err := (Scenario{Guest: "."}).scanGuest(); err != nil || udp != "" || w != "" {
		t.Fatalf("clean: %q %q %v", w, udp, err)
	}
}
