package config

import (
	"maps"
	"testing"
)

func TestMediaDeliveryProvidersEnvironment(t *testing.T) {
	t.Setenv(MediaDeliveryProvidersEnv, " TorBox=redirect, premiumize=Redirect,alldebrid=relay,realdebrid=relay,nosuch=sideways,")
	locks, err := integrationEnvironmentLocks()
	if err != nil {
		t.Fatal(err)
	}
	lock, ok := locks["server.mediaDeliveryProviders"]
	want := map[string]string{"torbox": "redirect", "premiumize": "redirect", "alldebrid": "relay", "realdebrid": "relay"}
	if !ok || lock.environment != MediaDeliveryProvidersEnv || !maps.Equal(lock.value.(map[string]string), want) {
		t.Fatalf("lock = %+v, %v", lock.value, ok)
	}
	for _, bad := range []string{"premiumize=sideways", "premiumize", "torbox:redirect"} {
		t.Setenv(MediaDeliveryProvidersEnv, bad)
		if _, err := integrationEnvironmentLocks(); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
	t.Setenv(MediaDeliveryProvidersEnv, "nosuch=redirect")
	locks, err = integrationEnvironmentLocks()
	if _, locked := locks["server.mediaDeliveryProviders"]; err != nil || locked {
		t.Fatalf("unknown names alone: locked=%v err=%v", locked, err)
	}
}
