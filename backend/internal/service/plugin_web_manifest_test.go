package service

import (
	"runtime"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/stretchr/testify/require"
)

func TestPluginManifestValidateWebPlugin(t *testing.T) {
	runtimePath := "runtimes/" + runtime.GOOS + "-" + runtime.GOARCH + "/plugin"
	manifest := PluginManifest{
		SchemaVersion: 1,
		ID:            "example.image-generation",
		Name:          "Image Generation",
		Version:       "1.0.0",
		Type:          "web",
		Routes:        []string{"/plugins/image-generation"},
		Requires: PluginRequirements{
			Sub2API:        ">=1.0.0",
			PluginProtocol: pluginv1.ProtocolVersion,
			TransportAPI:   pluginv1.TransportAPIVersion,
			UIBridge:       pluginv1.UIBridgeVersion,
		},
		Capabilities: []PluginCapability{{ID: PluginCapabilityWebApplication}},
		Runtimes:     map[string]PluginRuntime{runtime.GOOS + "-" + runtime.GOARCH: {Path: runtimePath}},
		UI:           PluginUIManifest{Entrypoint: "ui/index.html"},
		Files:        map[string]string{runtimePath: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "ui/index.html": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
	}
	require.NoError(t, manifest.Validate())
}

func TestPluginManifestRejectsUnsafeWebRoute(t *testing.T) {
	manifest := PluginManifest{Type: "web", Routes: []string{"/plugins/../admin"}}
	// Fill mandatory fields by using a known valid web manifest then change route.
	manifest.SchemaVersion = 1
	manifest.ID = "example.web"
	manifest.Name = "Example"
	manifest.Version = "1.0.0"
	manifest.Requires = PluginRequirements{Sub2API: ">=1.0.0", PluginProtocol: pluginv1.ProtocolVersion, TransportAPI: pluginv1.TransportAPIVersion, UIBridge: pluginv1.UIBridgeVersion}
	manifest.Capabilities = []PluginCapability{{ID: PluginCapabilityWebApplication}}
	runtimePath := "runtimes/" + runtime.GOOS + "-" + runtime.GOARCH + "/plugin"
	manifest.Runtimes = map[string]PluginRuntime{runtime.GOOS + "-" + runtime.GOARCH: {Path: runtimePath}}
	manifest.UI = PluginUIManifest{Entrypoint: "ui/index.html"}
	manifest.Files = map[string]string{runtimePath: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "ui/index.html": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}
	require.Error(t, manifest.Validate())
}
