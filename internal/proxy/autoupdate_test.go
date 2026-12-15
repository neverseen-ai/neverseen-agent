package proxy

import "testing"

// Unset means on, and a spelling that is neither is refused: "false" read as "on"
// is an agent updating itself where its owner wrote that it must not.
func TestAutoUpdateIsOnUnlessSwitchedOff(t *testing.T) {
	for value, want := range map[string]bool{"": true, "on": true, " ON ": true, "off": false, "Off": false} {
		t.Setenv(EnvAutoUpdate, value)
		got, err := autoUpdateFromEnv()
		if err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", value, got, err, want)
		}
	}
	for _, value := range []string{"false", "0", "no", "true"} {
		t.Setenv(EnvAutoUpdate, value)
		if on, err := autoUpdateFromEnv(); err == nil {
			t.Errorf("%q was read as %v; want a refusal", value, on)
		}
	}
}
