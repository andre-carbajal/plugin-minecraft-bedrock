// Package bedrock implements native BDS execution without a JVM dependency.
package bedrock

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/andre-carbajal/naviserver-plugin-sdk"
	"github.com/andre-carbajal/naviserver-plugin-sdk/properties"
	"github.com/andre-carbajal/plugin-minecraft-bedrock/internal/iconassets"
)

var PluginVersion = "1.0.0"

const ID = "minecraft-bedrock"
const CatalogURL = "https://raw.githubusercontent.com/EndstoneMC/bedrock-server-data/v2/versions.json"

const (
	maxCatalogBytes                = 1 << 20
	maxMetadataBytes               = 32 << 10
	maxArtifactBytes         int64 = 1 << 30
	maxExpandedArtifactBytes int64 = 2 << 30
	maxCatalogVersions             = 2048

	osWindows = "windows"
	osLinux   = "linux"
	archAMD64 = "amd64"

	catalogHost          = "raw.githubusercontent.com"
	serverPropertiesFile = "server.properties"
	defaultNetherNetUDP  = "19133-19142"

	transportNetherNet = "nethernet"
	transportRakNet    = "raknet"

	keyTransport           = "transport"
	keyIncludeSnapshots    = "includeSnapshots"
	keyServerIP            = "server-ip"
	keyServerPort          = "server-port"
	keyServerPortV6        = "server-portv6"
	keyServerUDPPorts      = "server-udp-ports"
	keyEnableLANVisibility = "enable-lan-visibility"
	keyMaxPlayers          = "max-players"
	keyLevelName           = "level-name"
	keyServerName          = "server-name"

	errFmtInvalidSetting  = "invalid %s"
	errInvalidCatalog     = "invalid Bedrock version catalog"
	errInvalidArtifactURL = "invalid official game artifact URL"
	errBDSMissing         = "BDS executable missing"
	errProviderSizeLimit  = "provider response exceeds size limit"
)

var releaseVersionPattern = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
var previewVersionPattern = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}-preview\.[0-9]{1,3}$`)

var (
	defaultClientOnce sync.Once
	defaultHTTPClient *http.Client

	osReleaseOnce             sync.Once
	cachedDistribution        string
	cachedDistributionVersion string

	manifestOnce   sync.Once
	cachedManifest sdk.Manifest

	defaultAdapterOnce sync.Once
	defaultAdapter     *Adapter
)

// Adapter permits provider-free tests without exposing artifact URL overrides to users.
type Adapter struct {
	Client                                      *http.Client
	MetadataURL                                 string
	OS, Arch, Distribution, DistributionVersion string
	AllowTestHTTP                               bool
}

func sharedHTTPClient() *http.Client {
	defaultClientOnce.Do(func() {
		transport := &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
		defaultHTTPClient = &http.Client{Transport: transport}
	})
	return defaultHTTPClient
}

func detectOSRelease() (string, string) {
	osReleaseOnce.Do(func() {
		b, err := os.ReadFile("/etc/os-release")
		if err != nil {
			return
		}
		for l := range strings.SplitSeq(string(b), "\n") {
			kv := strings.SplitN(l, "=", 2)
			if len(kv) != 2 {
				continue
			}
			v := strings.Trim(kv[1], `"`)
			if kv[0] == "ID" {
				cachedDistribution = v
			}
			if kv[0] == "VERSION_ID" {
				cachedDistributionVersion = v
			}
		}
	})
	return cachedDistribution, cachedDistributionVersion
}

func New() *Adapter {
	dist, distVersion := detectOSRelease()
	return &Adapter{
		Client:              sharedHTTPClient(),
		MetadataURL:         CatalogURL,
		OS:                  runtime.GOOS,
		Arch:                runtime.GOARCH,
		Distribution:        dist,
		DistributionVersion: distVersion,
	}
}

func numPtr(v float64) *float64 { return &v }

func Manifest() sdk.Manifest {
	manifestOnce.Do(func() {
		cachedManifest = sdk.Manifest{
			SchemaVersion: 1, ID: ID, Name: "Minecraft Bedrock", Version: PluginVersion,
			NaviServerRange: ">=0.0.0", ProtocolMajor: 1, EntryPoint: entryPoint(),
			Icon:       "assets/" + iconassets.Bedrock,
			UI:         []sdk.UIContribution{{ID: "create-bedrock", Title: "Minecraft Bedrock", Scope: "create", TypeID: ID, Path: "create.html", Operations: []string{"create.options"}}},
			Operations: []sdk.OperationDescriptor{{Method: "create.options", Scope: "create", Permission: "admin"}},
			Platforms: []sdk.Platform{
				{OS: osLinux, Arch: archAMD64, Distribution: "ubuntu", MinVersion: "22.04"},
				{OS: osWindows, Arch: archAMD64},
			},
			Types: []sdk.ServerType{{
				ID: ID, Name: "Minecraft Bedrock", Capabilities: sdk.Capabilities{Console: true, Files: true, Backups: true},
				// NetherNet opens one UDP gameplay port per player slot; this
				// contiguous allocation deliberately tracks max-players.
				PortAllocations: []sdk.PortAllocation{
					{Name: "signaling", Protocol: "tcp", ConfigKey: keyServerPort, HostConfigKey: keyServerIP, When: map[string]any{keyTransport: transportNetherNet}, Primary: true},
					{Name: "gameplay-0", Protocol: "udp", ConfigKey: keyServerUDPPorts, CountConfigKey: keyMaxPlayers, HostConfigKey: keyServerIP, When: map[string]any{keyTransport: transportNetherNet}},
					{Name: "game-ipv4", Protocol: "udp", ConfigKey: keyServerPort, Host: "0.0.0.0", When: map[string]any{keyTransport: transportRakNet}, Primary: true},
					{Name: "game-ipv6", Protocol: "udp", ConfigKey: keyServerPortV6, Host: "::", When: map[string]any{keyTransport: transportRakNet}},
					{Name: "lan-ipv4", Protocol: "udp", Host: "0.0.0.0", Port: 19132, When: map[string]any{keyTransport: transportRakNet, keyEnableLANVisibility: true}},
					{Name: "lan-ipv6", Protocol: "udp", Host: "::", Port: 19133, When: map[string]any{keyTransport: transportRakNet, keyEnableLANVisibility: true}},
				},
				Configuration: sdk.Schema{Type: "object", Properties: map[string]sdk.Schema{
					keyServerName:                     {Type: "string", Title: "Server Name", Default: "Dedicated Server", Description: "Display name shown in the in-game server list (semicolons are not allowed)."},
					"gamemode":                        {Type: "string", Title: "Game Mode", Default: "survival", Enum: []any{"survival", "creative", "adventure"}, Description: "Default game mode for new players."},
					"difficulty":                      {Type: "string", Title: "Difficulty", Default: "easy", Enum: []any{"peaceful", "easy", "normal", "hard"}, Description: "World difficulty level."},
					keyLevelName:                      {Type: "string", Title: "World Name", Default: "Bedrock level", Description: "World folder name stored inside /worlds."},
					"default-player-permission-level": {Type: "string", Title: "Default Permission", Default: "member", Enum: []any{"visitor", "member", "operator"}, Description: "Permission level assigned to players when they first join."},
					"chat-restriction":                {Type: "string", Title: "Chat Restriction", Default: "None", Enum: []any{"None", "Dropped", "Disabled"}, Description: "Restriction applied to in-game player chat."},
					keyMaxPlayers:                     {Type: "integer", Title: "Max Players", Default: 10, Minimum: numPtr(1), Maximum: numPtr(1000), Description: "Maximum number of connected players."},
					"view-distance":                   {Type: "integer", Title: "View Distance", Default: 32, Minimum: numPtr(5), Maximum: numPtr(96), Description: "Maximum allowed view distance in chunks."},
					"tick-distance":                   {Type: "integer", Title: "Tick Distance", Default: 4, Minimum: numPtr(4), Maximum: numPtr(12), Description: "Chunks around players that are actively ticked (4–12)."},
					"player-idle-timeout":             {Type: "integer", Title: "Idle Kick Timeout (min)", Default: 30, Minimum: numPtr(0), Maximum: numPtr(1440), Description: "Minutes before kicking idle players (0 disables auto-kick)."},
					"max-threads":                     {Type: "integer", Title: "Max Threads", Default: 8, Minimum: numPtr(0), Maximum: numPtr(64), Description: "Maximum worker threads the server tries to use (0 for automatic)."},
					"online-mode":                     {Type: "boolean", Title: "Online Mode", Default: true, Description: "Require players to authenticate with Xbox Live."},
					"allow-list":                      {Type: "boolean", Title: "Allowlist", Default: false, Description: "Only allow players listed in allowlist.json to join."},
					"allow-cheats":                    {Type: "boolean", Title: "Allow Cheats", Default: false, Description: "Allow commands and cheats in-game."},
					"force-gamemode":                  {Type: "boolean", Title: "Force Game Mode", Default: false, Description: "Force players into the configured game mode instead of the world's saved mode."},
					"texturepack-required":            {Type: "boolean", Title: "Require Resource Packs", Default: false, Description: "Require clients to accept the server's resource packs."},
					"disable-custom-skins":            {Type: "boolean", Title: "Disable Custom Skins", Default: false, Description: "Disable custom skins outside Marketplace assets."},
					keyTransport:                      {Type: "string", Default: transportNetherNet, Enum: []any{transportNetherNet, transportRakNet}},
					keyServerIP:                       {Type: "string", Default: ""},
					keyServerUDPPorts:                 {Type: "string", Default: defaultNetherNetUDP, Description: "Automatically allocated local UDP gameplay range for NetherNet (one port per max-player slot); NAT providers may translate it."},
					keyServerPort:                     {Type: "integer", Default: 19132},
					keyServerPortV6:                   {Type: "integer", Default: 19133},
					keyEnableLANVisibility:            {Type: "boolean", Default: false},
					keyIncludeSnapshots:               {Type: "boolean", Default: false},
				}},
			}},
		}
	})
	return cachedManifest
}

func requirements() []sdk.ConsentRequirement {
	return []sdk.ConsentRequirement{{ID: "minecraft-eula", Title: "Minecraft EULA", URL: "https://www.minecraft.net/en-us/eula", Version: "current"}, {ID: "minecraft-privacy", Title: "Minecraft Privacy Policy", URL: "https://privacy.microsoft.com/privacystatement", Version: "current"}}
}

func accepted(c sdk.ServerContext) bool {
	return sdk.HasAllConsents(c.Consent, requirements())
}

func parseUbuntuVersion(raw string) (int, int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) < 2 {
		return 0, 0, false
	}
	nums := make([]int, len(parts))
	for i, part := range parts {
		if part == "" {
			return 0, 0, false
		}
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		nums[i] = n
	}
	return nums[0], nums[1], true
}

func (a *Adapter) host() error {
	if a.Arch != archAMD64 {
		return &sdk.RPCError{Code: sdk.RPCCodeUnsupportedHost, Message: "BDS requires an x86_64 host"}
	}
	if a.OS == osWindows {
		return nil
	}
	if a.OS != osLinux || a.Distribution != "ubuntu" {
		return &sdk.RPCError{Code: sdk.RPCCodeUnsupportedHost, Message: "BDS requires Windows or Ubuntu 22.04+; this host is unsupported"}
	}
	major, minor, ok := parseUbuntuVersion(a.DistributionVersion)
	if !ok || major < 22 || (major == 22 && minor < 4) {
		return &sdk.RPCError{Code: sdk.RPCCodeUnsupportedHost, Message: "BDS requires Ubuntu 22.04 or newer"}
	}
	return nil
}

func configuration(c sdk.ServerContext) (map[string]any, error) {
	return validateConfiguration(c, false)
}

func validateConfiguration(c sdk.ServerContext, allowEmptyUDPPorts bool) (map[string]any, error) {
	props := Manifest().Types[0].Configuration.Properties
	out := make(map[string]any, len(props))
	for k, s := range props {
		out[k] = s.Default
	}
	for k, v := range c.Configuration {
		if _, ok := out[k]; !ok {
			return nil, fmt.Errorf("unsupported Bedrock setting %s", k)
		}
		out[k] = v
	}
	if c.Port != 0 {
		if _, ok := c.Configuration[keyServerPort]; !ok {
			out[keyServerPort] = c.Port
		}
	}
	for k, s := range props {
		validated, err := validateConfigField(k, s, out[k])
		if err != nil {
			return nil, err
		}
		out[k] = validated
	}
	if err := validateBedrockSettings(out, allowEmptyUDPPorts); err != nil {
		return nil, err
	}
	return out, nil
}

func validateConfigField(key string, spec sdk.Schema, val any) (any, error) {
	switch spec.Type {
	case "integer":
		return validateIntegerField(key, spec, val)
	case "boolean":
		if _, ok := val.(bool); !ok {
			return nil, fmt.Errorf("%s must be boolean", key)
		}
		return val, nil
	case "string":
		if err := validateStringField(key, spec, val); err != nil {
			return nil, err
		}
		return val, nil
	default:
		return val, nil
	}
}

func validateIntegerField(key string, spec sdk.Schema, val any) (int, error) {
	n, ok := val.(int)
	if !ok {
		f, yes := val.(float64)
		if !yes || f != float64(int(f)) {
			return 0, fmt.Errorf("%s must be integer", key)
		}
		n = int(f)
	}
	if spec.Minimum != nil && float64(n) < *spec.Minimum {
		return 0, fmt.Errorf(errFmtInvalidSetting, key)
	}
	if spec.Maximum != nil && float64(n) > *spec.Maximum {
		return 0, fmt.Errorf(errFmtInvalidSetting, key)
	}
	if spec.Minimum == nil && (n < 1 || (strings.HasPrefix(key, keyServerPort) && n > 65535)) {
		return 0, fmt.Errorf(errFmtInvalidSetting, key)
	}
	return n, nil
}

func validateStringField(key string, spec sdk.Schema, val any) error {
	str, ok := val.(string)
	if !ok || strings.ContainsAny(str, "\r\n") {
		return fmt.Errorf(errFmtInvalidSetting, key)
	}
	if len(spec.Enum) > 0 && !slices.Contains(spec.Enum, any(str)) {
		return fmt.Errorf(errFmtInvalidSetting, key)
	}
	return nil
}

func validateBedrockSettings(out map[string]any, allowEmptyUDPPorts bool) error {
	level := out[keyLevelName].(string)
	if level == "" || level == "." || level == ".." || strings.ContainsAny(level, "/\\\x00") {
		return errors.New("level-name must be a single directory name")
	}
	if strings.Contains(out[keyServerName].(string), ";") {
		return errors.New("server-name cannot contain semicolon")
	}
	if ip := out[keyServerIP].(string); ip != "" && net.ParseIP(ip) == nil {
		return errors.New("server-ip must be an IPv4 or IPv6 literal")
	}
	if out[keyTransport] == transportNetherNet {
		rawPorts := out[keyServerUDPPorts].(string)
		if allowEmptyUDPPorts && strings.TrimSpace(rawPorts) == "" {
			return nil
		}
		if _, err := udpRanges(rawPorts); err != nil {
			return err
		}
	}
	return nil
}

func reportProgress(ctx context.Context, c sdk.ServerContext, percent float64, message string) {
	sdk.ReportServerProgress(ctx, c, percent, message)
}

func endpoints(conf map[string]any) []sdk.Endpoint {
	if conf[keyTransport] == transportNetherNet {
		host := conf[keyServerIP].(string)
		out := []sdk.Endpoint{{Name: "signaling", Protocol: "tcp", Host: host, Port: conf[keyServerPort].(int)}}
		ranges, _ := udpRanges(conf[keyServerUDPPorts].(string))
		for i, r := range ranges {
			end := r[1]
			if end == r[0] {
				end = 0
			}
			out = append(out, sdk.Endpoint{Name: fmt.Sprintf("gameplay-%d", i), Protocol: "udp", Host: host, Port: r[0], PortEnd: end})
		}
		return out
	}
	a, b := conf[keyServerPort].(int), conf[keyServerPortV6].(int)
	out := []sdk.Endpoint{{Name: "game-ipv4", Protocol: "udp", Host: "0.0.0.0", Port: a}, {Name: "game-ipv6", Protocol: "udp", Host: "::", Port: b}}
	if conf[keyEnableLANVisibility] == true {
		if a != 19132 {
			out = append(out, sdk.Endpoint{Name: "lan-ipv4", Protocol: "udp", Host: "0.0.0.0", Port: 19132})
		}
		if b != 19133 {
			out = append(out, sdk.Endpoint{Name: "lan-ipv6", Protocol: "udp", Host: "::", Port: 19133})
		}
	}
	return out
}

func executable(goos string) string {
	if goos == osWindows {
		return "bedrock_server.exe"
	}
	return "bedrock_server"
}

func Handle(ctx context.Context, m string, p json.RawMessage) (any, error) {
	defaultAdapterOnce.Do(func() {
		defaultAdapter = New()
	})
	return defaultAdapter.Handle(ctx, m, p)
}

func (a *Adapter) Handle(ctx context.Context, m string, p json.RawMessage) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m == "create.options" {
		return a.handleCreateOptions(ctx, p)
	}
	if res, handled, err := handleStatelessMethod(m, p); handled {
		return res, err
	}
	var c sdk.ServerContext
	if err := json.Unmarshal(p, &c); err != nil {
		return nil, err
	}
	conf, err := configuration(c)
	if err != nil {
		return nil, err
	}
	return a.handleServerMethod(ctx, m, c, conf)
}

func (a *Adapter) handleCreateOptions(ctx context.Context, p json.RawMessage) (any, error) {
	var request struct {
		TypeID string `json:"typeId"`
		Params struct {
			IncludeSnapshots bool `json:"includeSnapshots"`
		} `json:"params"`
	}
	if err := json.Unmarshal(p, &request); err != nil {
		return nil, err
	}
	if request.TypeID != ID {
		return nil, errors.New("invalid creation type")
	}
	catalog, err := a.catalog(ctx)
	if err != nil {
		return nil, err
	}
	versions := append([]string(nil), catalog.Release.Versions...)
	if request.Params.IncludeSnapshots {
		versions = append(versions, catalog.Preview.Versions...)
	}
	return map[string]any{"versions": versions}, nil
}

func handleStatelessMethod(m string, p json.RawMessage) (any, bool, error) {
	switch m {
	case sdk.MethodTunnelDescribe:
		res, err := handleTunnelDescribe(p)
		return res, true, err
	case sdk.MethodTunnelSync:
		var req sdk.TunnelSyncRequest
		if err := json.Unmarshal(p, &req); err != nil {
			return nil, true, err
		}
		res, err := syncNetherNetTunnel(req)
		return res, true, err
	case "restore.prepare":
		var restore sdk.RestoreContext
		if err := json.Unmarshal(p, &restore); err != nil {
			return nil, true, err
		}
		res, err := prepareRestore(restore)
		return res, true, err
	case "handshake":
		return Manifest(), true, nil
	case "reconcile":
		return map[string]bool{"ack": true}, true, nil
	case "consent.requirements":
		return requirements(), true, nil
	case "metrics":
		return sdk.Metrics{}, true, nil
	default:
		return nil, false, nil
	}
}

func handleTunnelDescribe(p json.RawMessage) (sdk.TunnelDescriptor, error) {
	var c sdk.ServerContext
	if err := json.Unmarshal(p, &c); err != nil {
		return sdk.TunnelDescriptor{}, err
	}
	transport := strings.ToLower(strings.TrimSpace(sdk.ConfigString(c.Configuration, keyTransport, transportNetherNet)))
	proto := "both"
	playitType := "nethernet-with-signaling"
	if transport == transportRakNet {
		proto = "udp"
		playitType = ID
	}
	localPort := c.Port
	if localPort <= 0 {
		localPort = sdk.ConfigInt(c.Configuration, keyServerPort, 19132)
	}
	return sdk.TunnelDescriptor{
		Supported:     false,
		Protocol:      proto,
		LocalIP:       sdk.ConfigString(c.Configuration, keyServerIP, ""),
		LocalPort:     localPort,
		ProviderHints: map[string]string{"playit.tunnelType": playitType},
	}, nil
}

func (a *Adapter) handleServerMethod(ctx context.Context, m string, c sdk.ServerContext, conf map[string]any) (any, error) {
	switch m {
	case "configuration.validate":
		return conf, nil
	case "configuration.apply":
		if err := applyProperties(c.Directory, conf, true); err != nil {
			return nil, err
		}
		return conf, nil
	case "backup.policy":
		return sdk.BackupPolicy{Includes: []string{"worlds", serverPropertiesFile, "allowlist.json", "permissions.json", "behavior_packs", "resource_packs"}}, nil
	case "execution.plan":
		return a.handleExecutionPlan(c, conf)
	case "provision.import":
		return a.handleImport(ctx, c)
	case "provision.install", "provision.update":
		if !accepted(c) {
			return nil, errors.New("Minecraft EULA and privacy consent required before any download")
		}
		if err := a.host(); err != nil {
			return nil, err
		}
		version, err := a.install(ctx, c, m == "provision.update", conf)
		if err != nil {
			return nil, err
		}
		reportProgress(ctx, c, 100, "Installation complete")
		return sdk.ProvisionResult{Version: version, Configuration: conf}, nil
	default:
		return nil, fmt.Errorf("unsupported method %q", m)
	}
}

func (a *Adapter) handleExecutionPlan(c sdk.ServerContext, conf map[string]any) (sdk.ExecutionPlan, error) {
	if err := a.host(); err != nil {
		return sdk.ExecutionPlan{}, err
	}
	binPath := filepath.Join(c.Directory, executable(a.OS))
	info, err := os.Stat(binPath)
	if err != nil || info.IsDir() {
		return sdk.ExecutionPlan{}, errors.New(errBDSMissing)
	}
	env := map[string]string{}
	if a.OS == osLinux {
		env["LD_LIBRARY_PATH"] = c.Directory
	}
	return sdk.ExecutionPlan{
		Executable:   binPath,
		Directory:    c.Directory,
		Env:          env,
		Endpoints:    endpoints(conf),
		Stop:         sdk.StopPlan{Command: "stop", TimeoutSeconds: 30},
		ReadyPattern: "Server started",
	}, nil
}

func (a *Adapter) handleImport(ctx context.Context, c sdk.ServerContext) (sdk.ProvisionResult, error) {
	reportProgress(ctx, c, 10, "Validating existing installation")
	if err := a.host(); err != nil {
		return sdk.ProvisionResult{}, err
	}
	if info, err := os.Stat(filepath.Join(c.Directory, executable(a.OS))); err != nil || info.IsDir() {
		return sdk.ProvisionResult{}, errors.New(errBDSMissing)
	}
	if _, err := os.Stat(filepath.Join(c.Directory, serverPropertiesFile)); err != nil {
		return sdk.ProvisionResult{}, err
	}
	imported, err := readProperties(c.Directory, c.Version)
	if err != nil {
		return sdk.ProvisionResult{}, err
	}
	reportProgress(ctx, c, 100, "Import complete")
	return sdk.ProvisionResult{Version: c.Version, Configuration: imported}, nil
}

type versionCatalog struct {
	Release versionChannel `json:"release"`
	Preview versionChannel `json:"preview"`
}

type versionChannel struct {
	Latest   string   `json:"latest"`
	Versions []string `json:"versions"`
}

type versionMetadata struct {
	Version string `json:"version"`
	Binary  struct {
		Linux struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"linux"`
		Windows struct {
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"windows"`
	} `json:"binary"`
}

func validVersionID(version string, preview bool) bool {
	if preview {
		return previewVersionPattern.MatchString(version)
	}
	return releaseVersionPattern.MatchString(version)
}

func validateVersionChannel(channel versionChannel, preview bool) error {
	if len(channel.Versions) == 0 || len(channel.Versions) > maxCatalogVersions || !validVersionID(channel.Latest, preview) {
		return errors.New(errInvalidCatalog)
	}
	seen := make(map[string]struct{}, len(channel.Versions))
	latestFound := false
	for _, version := range channel.Versions {
		if len(version) > 64 || !validVersionID(version, preview) {
			return errors.New(errInvalidCatalog)
		}
		if _, exists := seen[version]; exists {
			return errors.New(errInvalidCatalog)
		}
		seen[version] = struct{}{}
		latestFound = latestFound || version == channel.Latest
	}
	if !latestFound {
		return errors.New(errInvalidCatalog)
	}
	return nil
}

func (a *Adapter) catalog(ctx context.Context) (versionCatalog, error) {
	var catalog versionCatalog
	data, err := a.get(ctx, a.MetadataURL, maxCatalogBytes, catalogHost)
	if err != nil {
		return catalog, err
	}
	if err = json.Unmarshal(data, &catalog); err != nil {
		return catalog, err
	}
	if err = validateVersionChannel(catalog.Release, false); err != nil {
		return catalog, err
	}
	if len(catalog.Preview.Versions) > 0 {
		if err = validateVersionChannel(catalog.Preview, true); err != nil {
			return catalog, err
		}
	}
	for _, preview := range catalog.Preview.Versions {
		if slices.Contains(catalog.Release.Versions, preview) {
			return catalog, errors.New(errInvalidCatalog)
		}
	}
	return catalog, nil
}

func (a *Adapter) metadataURL(channel, version string) (string, error) {
	base, err := url.Parse(a.MetadataURL)
	if err != nil || base.Scheme == "" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || !strings.HasSuffix(base.Path, "/versions.json") {
		return "", errors.New("invalid Bedrock catalog URL")
	}
	base.Path = strings.TrimSuffix(base.Path, "/versions.json")
	base.Path += "/" + channel + "/" + version + "/metadata.json"
	base.RawPath = ""
	return base.String(), nil
}

func officialArtifactURL(raw, osName string, preview bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || path.Clean(u.Path) != u.Path {
		return errors.New(errInvalidArtifactURL)
	}
	if u.Hostname() != "www.minecraft.net" && u.Hostname() != "minecraft.net" {
		return errors.New("unexpected game artifact provider")
	}
	name := path.Base(u.Path)
	if path.Dir(path.Dir(u.Path)) != "/bedrockdedicatedserver" || !strings.HasPrefix(name, "bedrock-server-") || !strings.HasSuffix(name, ".zip") || strings.ContainsAny(name, "\\\x00") || len(name) > 128 {
		return errors.New(errInvalidArtifactURL)
	}
	wantDirectory := "bin-linux"
	if osName == osWindows {
		wantDirectory = "bin-win"
	}
	if preview {
		wantDirectory += "-preview"
	}
	dir := path.Base(path.Dir(u.Path))
	if dir != wantDirectory {
		return errors.New(errInvalidArtifactURL)
	}
	return nil
}

func artifactHosts() []string {
	return []string{"www.minecraft.net", "minecraft.net", "minecraft.azureedge.net"}
}

func (a *Adapter) openStream(ctx context.Context, rawURL string, maxBytes int64, allowedHosts ...string) (*http.Response, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.User != nil {
		return nil, errors.New("invalid provider URL")
	}
	if !a.allowedURL(parsed, allowedHosts) {
		return nil, errors.New("unexpected provider URL")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 NaviServer-Bedrock/"+PluginVersion)
	baseClient := a.Client
	if baseClient == nil {
		baseClient = sharedHTTPClient()
	}
	clientCopy := *baseClient
	clientCopy.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !a.allowedURL(req.URL, allowedHosts) {
			return errors.New("unexpected provider redirect")
		}
		if len(via) >= 10 {
			return errors.New("too many provider redirects")
		}
		return nil
	}
	res, err := clientCopy.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("provider HTTP %d", res.StatusCode)
	}
	if res.ContentLength > maxBytes {
		_ = res.Body.Close()
		return nil, errors.New(errProviderSizeLimit)
	}
	return res, nil
}

func (a *Adapter) get(ctx context.Context, rawURL string, maxBytes int64, allowedHosts ...string) ([]byte, error) {
	res, err := a.openStream(ctx, rawURL, maxBytes, allowedHosts...)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New(errProviderSizeLimit)
	}
	return data, nil
}

func (a *Adapter) downloadVerifiedArchive(ctx context.Context, rawURL, checksum, parentDir string) (string, error) {
	res, err := a.openStream(ctx, rawURL, maxArtifactBytes, artifactHosts()...)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	if err := os.MkdirAll(parentDir, 0700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(parentDir, ".bds-archive-*.zip")
	if err != nil {
		return "", err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(res.Body, maxArtifactBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if written > maxArtifactBytes {
		return "", errors.New(errProviderSizeLimit)
	}
	digest := hex.EncodeToString(hasher.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(digest), []byte(checksum)) != 1 {
		return "", errors.New("Bedrock artifact SHA-256 mismatch")
	}
	cleanup = false
	return tmpPath, nil
}

func (a *Adapter) allowedURL(u *url.URL, allowedHosts []string) bool {
	if a.AllowTestHTTP && isLoopbackHTTP(u.String()) {
		return u.User == nil
	}
	if u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return false
	}
	return slices.Contains(allowedHosts, u.Hostname())
}

func isLoopbackHTTP(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
}

func (a *Adapter) artifact(ctx context.Context, requested string, includeSnapshots bool) (string, string, string, error) {
	catalog, err := a.catalog(ctx)
	if err != nil {
		return "", "", "", err
	}
	version := requested
	if version == "" || version == "latest" {
		version = catalog.Release.Latest
	}
	channel, preview := "release", false
	if validVersionID(version, true) {
		if !includeSnapshots {
			return "", "", "", errors.New("Bedrock previews require includeSnapshots")
		}
		channel, preview = "preview", true
	} else if !validVersionID(version, false) {
		return "", "", "", errors.New("invalid Bedrock version")
	}
	versions := catalog.Release.Versions
	if preview {
		versions = catalog.Preview.Versions
	}
	if !slices.Contains(versions, version) {
		return "", "", "", errors.New("requested Bedrock version is unavailable")
	}
	metaURL, err := a.metadataURL(channel, version)
	if err != nil {
		return "", "", "", err
	}
	data, err := a.get(ctx, metaURL, maxMetadataBytes, catalogHost)
	if err != nil {
		return "", "", "", err
	}
	var metadata versionMetadata
	if err = json.Unmarshal(data, &metadata); err != nil {
		return "", "", "", err
	}
	if metadata.Version != version {
		return "", "", "", errors.New("Bedrock metadata version mismatch")
	}
	artifactURL, checksum, err := a.selectArtifactForOS(metadata)
	if err != nil {
		return "", "", "", err
	}
	if !(a.AllowTestHTTP && isLoopbackHTTP(artifactURL)) {
		if err = officialArtifactURL(artifactURL, a.OS, preview); err != nil {
			return "", "", "", err
		}
	}
	checksum = strings.ToLower(checksum)
	if len(checksum) != sha256.Size*2 {
		return "", "", "", errors.New("invalid Bedrock artifact SHA-256")
	}
	if _, err = hex.DecodeString(checksum); err != nil {
		return "", "", "", errors.New("invalid Bedrock artifact SHA-256")
	}
	return version, artifactURL, checksum, nil
}

func (a *Adapter) selectArtifactForOS(metadata versionMetadata) (string, string, error) {
	switch a.OS {
	case osWindows:
		return metadata.Binary.Windows.URL, metadata.Binary.Windows.SHA256, nil
	case osLinux:
		return metadata.Binary.Linux.URL, metadata.Binary.Linux.SHA256, nil
	default:
		return "", "", errors.New("unsupported Bedrock artifact operating system")
	}
}

func (a *Adapter) install(ctx context.Context, c sdk.ServerContext, update bool, conf map[string]any) (string, error) {
	progress := func(percent float64, message string) {
		if update {
			percent = 25 + percent*0.6
		}
		reportProgress(ctx, c, percent, message)
	}
	progress(5, "Loading Bedrock version catalog")
	includeSnapshots, _ := conf[keyIncludeSnapshots].(bool)
	version, artifact, checksum, err := a.artifact(ctx, c.Version, includeSnapshots)
	if err != nil {
		return "", err
	}
	progress(15, "Selecting compatible game artifact")
	parent := filepath.Dir(c.Directory)
	archivePath, err := a.downloadVerifiedArchive(ctx, artifact, checksum, parent)
	if err != nil {
		return "", err
	}
	defer os.Remove(archivePath)
	progress(40, "Downloading game artifact")

	stage, err := os.MkdirTemp(parent, ".bds-stage-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)

	if err = extractBDSArchive(ctx, archivePath, stage, progress); err != nil {
		return "", err
	}
	binary := filepath.Join(stage, executable(a.OS))
	if info, e := os.Stat(binary); e != nil || info.IsDir() {
		return "", errors.New("game archive missing executable")
	}
	if a.OS == osLinux {
		if err = os.Chmod(binary, 0700); err != nil {
			return "", err
		}
	}
	if err = a.publishInstall(ctx, c, parent, stage, update, conf, progress); err != nil {
		return "", err
	}
	return version, nil
}

func extractBDSArchive(ctx context.Context, archivePath, stage string, progress func(float64, string)) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer zr.Close()

	var expanded int64
	step := max(1, len(zr.File)/20)
	for i, f := range zr.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		if err = extractZipEntry(f, stage, &expanded); err != nil {
			return err
		}
		if i%step == 0 || i == len(zr.File)-1 {
			progress(40+35*float64(i+1)/float64(len(zr.File)), "Extracting game files")
		}
	}
	return nil
}

func extractZipEntry(f *zip.File, stage string, expanded *int64) error {
	name := filepath.FromSlash(f.Name)
	clean := filepath.Clean(name)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || strings.Contains(name, "\\") || f.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe game archive entry")
	}
	remaining := maxExpandedArtifactBytes - *expanded
	if remaining < 0 || f.UncompressedSize64 > uint64(remaining) {
		return errors.New("game archive exceeds expanded size limit")
	}
	target := filepath.Join(stage, clean)
	if f.FileInfo().IsDir() {
		return os.MkdirAll(target, 0700)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		_ = rc.Close()
		return err
	}
	written, copyErr := io.Copy(out, io.LimitReader(rc, remaining+1))
	closeInErr := rc.Close()
	closeOutErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeInErr != nil {
		return closeInErr
	}
	if closeOutErr != nil {
		return closeOutErr
	}
	*expanded += written
	if *expanded > maxExpandedArtifactBytes {
		return errors.New("game archive exceeds expanded size limit")
	}
	return nil
}

func (a *Adapter) publishInstall(ctx context.Context, c sdk.ServerContext, parent, stage string, update bool, conf map[string]any, progress func(float64, string)) error {
	if !update {
		entries, e := os.ReadDir(c.Directory)
		if e == nil && len(entries) > 0 {
			return errors.New("install directory must be empty; use import for existing data")
		}
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		if err := applyProperties(stage, conf, false); err != nil {
			return err
		}
		progress(95, "Publishing installation")
		if err := os.Remove(c.Directory); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.Rename(stage, c.Directory); err != nil {
			return err
		}
		progress(100, "Installation complete")
		return nil
	}
	// Prepare a complete replacement before switching; preserve all existing data.
	merged, err := os.MkdirTemp(parent, ".bds-merged-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(merged)
	if err = copyTree(ctx, c.Directory, merged, false); err != nil {
		return err
	}
	if err = copyTree(ctx, stage, merged, true); err != nil {
		return err
	}
	progress(80, "Preparing replacement")
	if err = sdk.SwapDirectory(c.Directory, merged); err != nil {
		return err
	}
	progress(95, "Applying version update")
	progress(100, "Update complete")
	return nil
}

func applyProperties(dir string, conf map[string]any, requireExisting bool) error {
	propsPath := filepath.Join(dir, serverPropertiesFile)
	if requireExisting {
		if _, err := os.Stat(propsPath); err != nil {
			return err
		}
	}
	f, err := properties.ParseFile(propsPath)
	if err != nil {
		return err
	}
	updates := make(map[string]string, len(conf))
	for key, v := range conf {
		if key == keyIncludeSnapshots || key == keyTransport {
			continue
		}
		updates[key] = fmt.Sprintf("%v", v)
	}
	f.SetMany(updates)
	return f.WriteAtomic(propsPath)
}

func copyTree(ctx context.Context, src, dst string, runtimeOnly bool) error {
	return sdk.CopyDir(ctx, src, dst, sdk.CopyDirOptions{
		Skip: func(rel string, _ os.DirEntry) bool {
			if !runtimeOnly {
				return false
			}
			first, _, _ := strings.Cut(rel, "/")
			return first == "worlds" || first == "behavior_packs" || first == "resource_packs" || first == serverPropertiesFile || first == "allowlist.json" || first == "permissions.json"
		},
		SymlinkErr:      errors.New("symlink in BDS installation is not supported"),
		EnsureParentDir: true,
	})
}

func readProperties(dir, version string) (map[string]any, error) {
	propsPath := filepath.Join(dir, serverPropertiesFile)
	if _, err := os.Stat(propsPath); err != nil {
		return nil, err
	}
	props, err := properties.ParseFile(propsPath)
	if err != nil {
		return nil, err
	}
	values := map[string]any{}
	schema := Manifest().Types[0].Configuration.Properties
	for key, spec := range schema {
		val, ok, err := parsePropertyValue(key, spec, props)
		if err != nil {
			return nil, err
		}
		if ok {
			values[key] = val
		}
	}
	if _, ok := values[keyTransport]; !ok {
		values[keyTransport] = inferTransport(dir, version)
	}
	allowEmptyUDPPorts := false
	if values[keyTransport] == transportNetherNet {
		if raw, ok := values[keyServerUDPPorts].(string); !ok || strings.TrimSpace(raw) == "" {
			// Import does not mutate ephemeral allocations; require configuration before launch.
			values[keyServerUDPPorts] = ""
			allowEmptyUDPPorts = true
		}
	}
	return validateConfiguration(sdk.ServerContext{Configuration: values}, allowEmptyUDPPorts)
}

func parsePropertyValue(key string, spec sdk.Schema, props *properties.File) (any, bool, error) {
	if key == keyServerUDPPorts {
		all := props.GetAll(key)
		if len(all) == 0 {
			return nil, false, nil
		}
		var nonEmpty []string
		for _, entry := range all {
			if entry != "" {
				nonEmpty = append(nonEmpty, entry)
			}
		}
		return strings.Join(nonEmpty, ","), true, nil
	}
	raw, ok := props.Get(key)
	if !ok {
		return nil, false, nil
	}
	switch spec.Type {
	case "integer":
		n, err := strconv.Atoi(raw)
		if err != nil {
			return nil, false, fmt.Errorf("invalid imported %s", key)
		}
		return n, true, nil
	case "boolean":
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return nil, false, fmt.Errorf("invalid imported %s", key)
		}
		return b, true, nil
	default:
		return raw, true, nil
	}
}

func inferTransport(dir, version string) string {
	doc, _ := os.ReadFile(filepath.Join(dir, "bedrock_server_how_to.html"))
	if currentNetherNet(version) || strings.Contains(string(doc), "<b>nethernet</b> (default)") {
		return transportNetherNet
	}
	return transportRakNet
}

func isLoopbackAddress(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if strings.EqualFold(trimmed, "localhost") {
		return true
	}
	ip := net.ParseIP(trimmed)
	return ip != nil && ip.IsLoopback()
}

func syncNetherNetTunnel(req sdk.TunnelSyncRequest) (sdk.TunnelSyncResult, error) {
	transport := strings.ToLower(strings.TrimSpace(sdk.ConfigString(req.Configuration, keyTransport, transportNetherNet)))
	if transport != transportNetherNet || strings.TrimSpace(req.Directory) == "" {
		return sdk.TunnelSyncResult{Handled: false}, nil
	}
	propsPath := filepath.Join(req.Directory, serverPropertiesFile)
	if _, err := os.Stat(propsPath); err != nil {
		return sdk.TunnelSyncResult{Handled: false}, err
	}
	f, err := properties.ParseFile(propsPath)
	if err != nil {
		return sdk.TunnelSyncResult{Handled: false}, err
	}

	localPort := req.LocalPort
	if localPort <= 0 {
		localPort = req.Port
	}
	if localPort <= 0 {
		localPort = sdk.ConfigInt(req.Configuration, keyServerPort, 19132)
	}

	updates := map[string]string{
		"server-public-ip": "",
	}
	if req.Active && strings.TrimSpace(req.PublicAddress) != "" {
		updates[keyServerUDPPorts] = strconv.Itoa(localPort)
		fileIP, _ := f.Get(keyServerIP)
		if isLoopbackAddress(fileIP) || isLoopbackAddress(sdk.ConfigString(req.Configuration, keyServerIP, "")) {
			updates[keyServerIP] = ""
		}
	} else {
		restored := strings.TrimSpace(sdk.ConfigString(req.Configuration, keyServerUDPPorts, ""))
		if restored == "" {
			restored = strconv.Itoa(localPort)
		}
		updates[keyServerUDPPorts] = restored
		if rawIP, hasIP := req.Configuration[keyServerIP]; hasIP {
			if ip, ok := rawIP.(string); ok {
				updates[keyServerIP] = strings.TrimSpace(ip)
			}
		}
	}

	f.SetMany(updates)
	if err := f.WriteAtomic(propsPath); err != nil {
		return sdk.TunnelSyncResult{Handled: false}, err
	}
	return sdk.TunnelSyncResult{Handled: true}, nil
}

func entryPoint() string {
	return sdk.EntryPoint(ID)
}

func currentNetherNet(version string) bool {
	v := strings.TrimPrefix(version, "1.")
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return false
	}
	a, e := strconv.Atoi(parts[0])
	if e != nil {
		return false
	}
	b, e := strconv.Atoi(parts[1])
	return e == nil && (a > 26 || (a == 26 && b >= 50))
}

func parsePortRange(v string) ([2]int, error) {
	bits := strings.Split(v, "-")
	if len(bits) > 2 {
		return [2]int{}, errors.New("invalid UDP range")
	}
	start, err := strconv.Atoi(bits[0])
	if err != nil || start < 1 || start > 65535 {
		return [2]int{}, errors.New("UDP port out of range")
	}
	end := start
	if len(bits) == 2 {
		end, err = strconv.Atoi(bits[1])
		if err != nil || end < start || end > 65535 {
			return [2]int{}, errors.New("invalid UDP range")
		}
	}
	return [2]int{start, end}, nil
}

func parseUDPEntry(entry string) ([2]int, error) {
	entry = strings.TrimSpace(entry)
	local := entry
	var external string
	if i := strings.LastIndex(entry, ":"); i >= 0 {
		local = entry[i+1:]
		prefix := entry[:i]
		if j := strings.LastIndex(prefix, ":"); j >= 0 {
			ip := strings.Trim(prefix[:j], "[]")
			if net.ParseIP(ip) == nil {
				return [2]int{}, errors.New("invalid UDP mapping IP")
			}
			external = prefix[j+1:]
		} else {
			external = prefix
		}
	}
	r, err := parsePortRange(local)
	if err != nil {
		return [2]int{}, err
	}
	if external != "" {
		ext, err := parsePortRange(external)
		if err != nil {
			return [2]int{}, err
		}
		if ext[1]-ext[0] != r[1]-r[0] {
			return [2]int{}, errors.New("UDP NAT ranges must have equal lengths")
		}
	}
	return r, nil
}

func rangesOverlap(existing [][2]int, r [2]int) bool {
	for _, old := range existing {
		if r[0] <= old[1] && old[0] <= r[1] {
			return true
		}
	}
	return false
}

// udpRanges validates the provider port grammar and returns locally allocated intervals.
func udpRanges(value string) ([][2]int, error) {
	if strings.TrimSpace(value) == "" {
		return nil, errors.New("server-udp-ports requires pinned local ports for NetherNet; configure before launch")
	}
	var out [][2]int
	for entry := range strings.SplitSeq(value, ",") {
		r, err := parseUDPEntry(entry)
		if err != nil {
			return nil, err
		}
		if rangesOverlap(out, r) {
			return nil, errors.New("overlapping local UDP ranges")
		}
		out = append(out, r)
	}
	return out, nil
}

func prepareRestore(r sdk.RestoreContext) (sdk.ProvisionResult, error) {
	return sdk.PrepareRestore(r, func(r sdk.RestoreContext) (sdk.ProvisionResult, error) {
		archived, err := readProperties(r.Directory, r.Version)
		if err != nil {
			return sdk.ProvisionResult{}, err
		}
		target := r.TargetConfiguration
		if target == nil {
			target = r.Configuration
		}
		targetContext := r.ServerContext
		targetContext.Configuration = target
		network, err := configuration(targetContext)
		if err != nil {
			return sdk.ProvisionResult{}, err
		}
		for _, key := range []string{keyServerPort, keyServerPortV6, keyTransport, keyServerUDPPorts, keyServerIP, keyEnableLANVisibility} {
			archived[key] = network[key]
		}
		if _, err = configuration(sdk.ServerContext{Configuration: archived}); err != nil {
			return sdk.ProvisionResult{}, err
		}
		if err = applyProperties(r.Directory, archived, true); err != nil {
			return sdk.ProvisionResult{}, err
		}
		return sdk.ProvisionResult{Version: r.Version, Configuration: archived}, nil
	})
}
