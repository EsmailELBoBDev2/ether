package config

import "testing"

func TestFormerDefaultEncoderLimitBecomesAutomaticOnce(t *testing.T) {
	for _, tc := range []struct {
		name, stored, previous string
		want                   int
	}{
		{"former default", `{"transcode":{"maxTranscodes":2}}`, "", AutomaticTranscodes},
		{"never saved", `{"transcode":{}}`, "", AutomaticTranscodes},
		{"owner's number", `{"transcode":{"maxTranscodes":4}}`, "", 4},
		{"no limit", `{"transcode":{"maxTranscodes":0}}`, "", 0},
		{"2 chosen instead of another number", `{"transcode":{"maxTranscodes":2}}`, `{"transcode":{"maxTranscodes":5}}`, 2},
		{"2 before and after another change", `{"transcode":{"maxTranscodes":2}}`, `{"transcode":{"maxTranscodes":2}}`, AutomaticTranscodes},
		{"2 chosen after the update", `{"transcode":{"maxTranscodes":2,"automaticLimitMigrated":true}}`, "", 2},
		{"damaged earlier copy", `{"transcode":{"maxTranscodes":2}}`, `{`, AutomaticTranscodes},
	} {
		cfg, _, err := decodeStartupConfig(Defaults(t.TempDir()), []byte(tc.stored), []byte(tc.previous))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cfg.Transcode.MaxTranscodes != tc.want || !cfg.Transcode.AutomaticLimitMigrated {
			t.Errorf("%s: limit %d (migrated %v), want %d", tc.name, cfg.Transcode.MaxTranscodes, cfg.Transcode.AutomaticLimitMigrated, tc.want)
		}
	}
	if d := Defaults(t.TempDir()); d.Transcode.MaxTranscodes != AutomaticTranscodes {
		t.Fatalf("new installs start with %d", d.Transcode.MaxTranscodes)
	}
}
