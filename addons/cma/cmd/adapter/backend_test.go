package main

import (
	"reflect"
	"testing"

	"github.com/agentkourier/agent-kourier/addons/cma/adapter"
	"github.com/agentkourier/agent-kourier/addons/cma/config"
)

// The backend creates sessions of the configured agent, in the configured environment, with the configured vaults.
func TestNewBackendCarriesTheSettings(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "fake-api-key-for-tests")
	cfg := config.Config{AgentID: "agent_test", EnvironmentID: "env_test", VaultIDs: []string{"vlt_a", "vlt_b"}}
	backend := newBackend(cfg.AgentID, cfg.EnvironmentID, cfg.VaultIDs)
	sdk, ok := backend.(*adapter.SDK)
	if !ok {
		t.Fatalf("newBackend = %T, want *adapter.SDK", backend)
	}
	if sdk.AgentID != cfg.AgentID || sdk.EnvironmentID != cfg.EnvironmentID || !reflect.DeepEqual(sdk.VaultIDs, cfg.VaultIDs) {
		t.Errorf("SDK agent %q, environment %q, vaults %q; want %q, %q, %q",
			sdk.AgentID, sdk.EnvironmentID, sdk.VaultIDs, cfg.AgentID, cfg.EnvironmentID, cfg.VaultIDs)
	}
}
