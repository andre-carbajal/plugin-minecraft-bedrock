package bedrock

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	sdk "github.com/andre-carbajal/naviserver-plugin-sdk"
	"github.com/andre-carbajal/naviserver-plugin-sdk/properties"
)

func TestTunnelDescribeAndSync(t *testing.T) {
	a := New()

	// Describe NetherNet
	raw, _ := json.Marshal(sdk.ServerContext{
		Port:          19132,
		Configuration: map[string]any{"transport": "nethernet", "server-ip": "127.0.0.1"},
	})
	res, err := a.Handle(context.Background(), sdk.MethodTunnelDescribe, raw)
	if err != nil {
		t.Fatalf("tunnel.describe failed: %v", err)
	}
	desc := res.(sdk.TunnelDescriptor)
	if desc.Supported || desc.Protocol != "both" || desc.LocalPort != 19132 || desc.LocalIP != "127.0.0.1" {
		t.Fatalf("unexpected descriptor: %#v", desc)
	}
	if desc.ProviderHints["playit.tunnelType"] != "nethernet-with-signaling" {
		t.Fatalf("expected nethernet-with-signaling hint, got %#v", desc.ProviderHints)
	}

	// Describe RakNet
	rawRak, _ := json.Marshal(sdk.ServerContext{
		Port:          19132,
		Configuration: map[string]any{"transport": "raknet"},
	})
	res, err = a.Handle(context.Background(), sdk.MethodTunnelDescribe, rawRak)
	if err != nil {
		t.Fatalf("tunnel.describe raknet failed: %v", err)
	}
	desc = res.(sdk.TunnelDescriptor)
	if desc.Protocol != "udp" || desc.ProviderHints["playit.tunnelType"] != "minecraft-bedrock" {
		t.Fatalf("expected udp + minecraft-bedrock hint for raknet, got %#v", desc)
	}

	// Sync NetherNet activate + deactivate
	dir := t.TempDir()
	propsPath := filepath.Join(dir, "server.properties")
	if err := os.WriteFile(propsPath, []byte("server-port=19132\nserver-udp-ports=19133-19142\nserver-ip=127.0.0.1\nserver-public-ip=1.2.3.4\n"), 0600); err != nil {
		t.Fatal(err)
	}

	syncReq, _ := json.Marshal(sdk.TunnelSyncRequest{
		ServerContext: sdk.ServerContext{
			Directory:     dir,
			Port:          19132,
			Configuration: map[string]any{"transport": "nethernet", "server-udp-ports": "19133-19142", "server-ip": "127.0.0.1"},
		},
		Provider:      "playit",
		Active:        true,
		PublicAddress: "example.gl.at.ply.gg:12345",
		LocalPort:     19132,
	})
	syncRes, err := a.Handle(context.Background(), sdk.MethodTunnelSync, syncReq)
	if err != nil {
		t.Fatalf("tunnel.sync active failed: %v", err)
	}
	if !syncRes.(sdk.TunnelSyncResult).Handled {
		t.Fatal("expected handled=true")
	}
	f, err := properties.ParseFile(propsPath)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("server-udp-ports"); v != "19132" {
		t.Fatalf("expected server-udp-ports=19132, got %q", v)
	}
	if v, _ := f.Get("server-public-ip"); v != "" {
		t.Fatalf("expected empty server-public-ip, got %q", v)
	}
	if v, _ := f.Get("server-ip"); v != "" {
		t.Fatalf("expected loopback server-ip cleared, got %q", v)
	}

	// Deactivate restores configured range and server-ip
	syncOff, _ := json.Marshal(sdk.TunnelSyncRequest{
		ServerContext: sdk.ServerContext{
			Directory:     dir,
			Port:          19132,
			Configuration: map[string]any{"transport": "nethernet", "server-udp-ports": "19133-19142", "server-ip": "127.0.0.1"},
		},
		Provider:  "playit",
		Active:    false,
		LocalPort: 19132,
	})
	if _, err := a.Handle(context.Background(), sdk.MethodTunnelSync, syncOff); err != nil {
		t.Fatalf("tunnel.sync inactive failed: %v", err)
	}
	f, err = properties.ParseFile(propsPath)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := f.Get("server-udp-ports"); v != "19133-19142" {
		t.Fatalf("expected restored server-udp-ports=19133-19142, got %q", v)
	}
	if v, _ := f.Get("server-ip"); v != "127.0.0.1" {
		t.Fatalf("expected restored server-ip=127.0.0.1, got %q", v)
	}
}
