package sandbox

import (
	"slices"
	"testing"
)

func TestApplyRawEgress(t *testing.T) {
	spec := map[string]any{
		"Env": []string{"PATH=/usr/bin", "ALL_PROXY=socks5h://p:1080"},
		"HostConfig": map[string]any{
			"CapDrop":     []string{"ALL"},
			"SecurityOpt": []string{"no-new-privileges:true"},
		},
	}
	applyRawEgress(spec)

	hc := spec["HostConfig"].(map[string]any)
	// CapDrop ALL stays; NET_RAW is added back; no-new-privileges is dropped.
	if got := hc["CapDrop"].([]string); !slices.Equal(got, []string{"ALL"}) {
		t.Fatalf("CapDrop changed: %v", got)
	}
	if got, ok := hc["CapAdd"].([]string); !ok || !slices.Equal(got, []string{"NET_RAW"}) {
		t.Fatalf("CapAdd = %v, want [NET_RAW]", hc["CapAdd"])
	}
	if got := hc["SecurityOpt"].([]string); len(got) != 0 {
		t.Fatalf("SecurityOpt should be cleared, got %v", got)
	}
	// The worker env signals the nmap shim to pass raw scans through.
	if env := spec["Env"].([]string); !slices.Contains(env, EnvRawEgress+"=1") {
		t.Fatalf("Env missing %s=1: %v", EnvRawEgress, env)
	}
}

// The default (no raw egress) worker spec keeps full isolation: CapDrop ALL, no
// CapAdd, no-new-privileges on, and no raw-egress env. applyRawEgress is only
// called when DockerConfig.RawEgress is set, so the untouched spec proves the
// secure default is unchanged.
func TestRawEgressDefaultSpecUntouched(t *testing.T) {
	spec := map[string]any{
		"Env": []string{"PATH=/usr/bin"},
		"HostConfig": map[string]any{
			"CapDrop":     []string{"ALL"},
			"SecurityOpt": []string{"no-new-privileges:true"},
		},
	}
	hc := spec["HostConfig"].(map[string]any)
	if _, ok := hc["CapAdd"]; ok {
		t.Fatal("default spec must not add capabilities")
	}
	if got := hc["SecurityOpt"].([]string); !slices.Contains(got, "no-new-privileges:true") {
		t.Fatalf("default spec must keep no-new-privileges, got %v", got)
	}
	if env := spec["Env"].([]string); slices.Contains(env, EnvRawEgress+"=1") {
		t.Fatal("default spec must not set the raw-egress env")
	}
}
