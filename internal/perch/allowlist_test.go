package perch

import "testing"

func TestManagedDefaultLocalModelIsQwen4(t *testing.T) {
	if defaultLocalModel != "qwen4-35b" {
		t.Fatalf("managed default Local model = %q, want qwen4-35b", defaultLocalModel)
	}
}

func TestAllowlistPinsQwen4AndKeepsTheOlderModels(t *testing.T) {
	want := map[string]string{
		"qwen4-35b":       "Qwen4-35B-A3B",
		"qwen36-35b":      "Qwen3.6-35B-A3B",
		"qwen3-coder-30b": "Qwen3-Coder-30B-A3B",
	}
	got := map[string]string{}
	for _, model := range allowlistedModels {
		if err := model.checkPinned(); err != nil {
			t.Errorf("%s: %v", model.ID, err)
		}
		got[model.ID] = model.Name
	}
	for id, name := range want {
		if got[id] != name {
			t.Errorf("allowlist %s = %q, want %q", id, got[id], name)
		}
	}
	for _, id := range []string{"qwen4-35b", "qwen4-35b-a3b-colibri"} {
		if localModels[id] != "Qwen4-35B-A3B" {
			t.Errorf("served id %s maps to %q, want Qwen4-35B-A3B", id, localModels[id])
		}
	}
}

func TestColibriPinIsV250(t *testing.T) {
	if pinnedColibri.Tag != "v2.5.0" {
		t.Fatalf("colibri pin tag = %q, want v2.5.0", pinnedColibri.Tag)
	}
	if pinnedColibri.SourceCommit != "250de8cee0a18a2fb5c4fb6ce5cf5a0d8532b5ca" {
		t.Fatalf("colibri source commit = %q, want v2.5.0", pinnedColibri.SourceCommit)
	}
	if pinnedColibri.Assets["linux-x86_64"] != "9e635d31f80cbd93cd5d1f5b73489fe7310ba355ee7fcba6651f08e5513b7dae" {
		t.Fatalf("linux-x86_64 digest = %q", pinnedColibri.Assets["linux-x86_64"])
	}
	if pinnedColibri.Assets["linux-aarch64"] != "f3ac113354a269daf2ab3e8a8e67383c835f784359ee8dbeba996e2c96067148" {
		t.Fatalf("linux-aarch64 digest = %q", pinnedColibri.Assets["linux-aarch64"])
	}
}
