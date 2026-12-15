package perch

import (
	"strings"
	"testing"
)

func testConfigBase(t *testing.T) string {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "k")
	return `[cloud]
auth = "api-key"

[slots.frontier]
model = "claude-opus-5-5"
`
}

func TestLoadConfigTreatsLegacyLocalAsBothSlots(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "external"
url = "http://127.0.0.1:8000"
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if config.Local == nil || config.Local.Mode != "external" {
		t.Fatalf("local: %+v", config.Local)
	}
	general, coder, err := config.localSlots()
	if err != nil {
		t.Fatal(err)
	}
	if general.Endpoint != "default" || coder.Endpoint != "default" {
		t.Fatalf("slots: %+v %+v", general, coder)
	}
	if general.Model != "" || coder.Model != "" {
		t.Fatalf("legacy leaves slot models unset for measurement: %+v %+v", general, coder)
	}
	if ep, ok := config.localEndpoint("default"); !ok || ep.URL != config.Local.URL {
		t.Fatalf("default endpoint: %+v", ep)
	}
}

func TestLoadConfigAcceptsNamedEndpointsAndSlotBindings(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local.endpoints.home]
mode = "managed"
model = "qwen36-35b"

[local.endpoints.gpu]
mode = "external"
url = "https://gpu-box:8000"

[local.slots.general]
model = "qwen36-35b"
endpoint = "home"

[local.slots.coder]
model = "qwen3-coder-30b"
endpoint = "gpu"
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	general, coder, err := config.localSlots()
	if err != nil {
		t.Fatal(err)
	}
	if general.Model != "qwen36-35b" || general.Endpoint != "home" {
		t.Fatalf("general: %+v", general)
	}
	if coder.Model != "qwen3-coder-30b" || coder.Endpoint != "gpu" {
		t.Fatalf("coder: %+v", coder)
	}
	home, ok := config.localEndpoint("home")
	if !ok || home.Mode != "managed" || home.Model != "qwen36-35b" {
		t.Fatalf("home: %+v", home)
	}
	if config.Local != home {
		t.Fatal("primary Local endpoint should be the general slot endpoint")
	}
}

func TestLoadConfigRejectsPlainHTTPToRemoteHostWithoutOptIn(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "external"
url = "http://gpu-box:8000"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "allow_plain_http") {
		t.Fatalf("want allow_plain_http error, got %v", err)
	}
}

func TestLoadConfigAcceptsPlainHTTPToRemoteHostWithOptIn(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "external"
url = "http://gpu-box:8000"
allow_plain_http = true
`)
	config, err := loadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	if config.Local == nil || !config.Local.AllowPlainHTTP {
		t.Fatalf("local: %+v", config.Local)
	}
}

func TestLoadConfigAcceptsPlainHTTPLoopbackWithoutOptIn(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "external"
url = "http://127.0.0.1:8000"
`)
	if _, err := loadConfig(file); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigRejectsUnknownSlotEndpoint(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local.endpoints.home]
mode = "managed"

[local.slots.general]
model = "qwen36-35b"
endpoint = "missing"

[local.slots.coder]
model = "qwen36-35b"
endpoint = "home"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("want unknown endpoint error, got %v", err)
	}
}

func TestLoadConfigRejectsNamedEndpointPlainHTTPWithoutOptIn(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local.endpoints.gpu]
mode = "external"
url = "http://gpu-box:8000"

[local.slots.general]
endpoint = "gpu"

[local.slots.coder]
endpoint = "gpu"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "allow_plain_http") || !strings.Contains(err.Error(), "local.endpoints.gpu") {
		t.Fatalf("want named-endpoint allow_plain_http error, got %v", err)
	}
}

func TestLoadConfigRejectsRootFieldsWithNamedEndpoints(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "managed"

[local.endpoints.home]
mode = "managed"

[local.slots.general]
endpoint = "home"

[local.slots.coder]
endpoint = "home"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "local.endpoint fields belong under [local.endpoints") {
		t.Fatalf("want root-fields rejection, got %v", err)
	}
}

func TestLoadConfigRejectsSecondManagedEndpoint(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local.endpoints.a]
mode = "managed"

[local.endpoints.b]
mode = "managed"

[local.slots.general]
endpoint = "a"

[local.slots.coder]
endpoint = "b"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "only one") || !strings.Contains(err.Error(), "managed") {
		t.Fatalf("want single-managed rejection, got %v", err)
	}
}

func TestLoadConfigRejectsLegacySlotsWithoutEndpoints(t *testing.T) {
	file := writeTestConfig(t, testConfigBase(t)+`
[local]
mode = "managed"

[local.slots.general]
endpoint = "default"
`)
	_, err := loadConfig(file)
	if err == nil || !strings.Contains(err.Error(), "local.slots requires local.endpoints") {
		t.Fatalf("want slots-without-endpoints rejection, got %v", err)
	}
}
