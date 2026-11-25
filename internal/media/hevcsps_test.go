package media

import (
	"encoding/hex"
	"testing"
)

// hvcC of a real OBS NVENC HEVC 2560x1440 stream, as sent for Twitch Enhanced
// Broadcasting. It is codec configuration, not a secret.
const realHVCC = "01016000000090000000000096f000fcfdf8f800000f03a00001001840010c01ffff016000000300900000030000030096954090a10001003e420101016000000300900000030000030096a001402005a16595529084645ff8c05a8080808200000300020000030078c00bbca2000089544000044aa208a2000100074401c0937c0cc9"

func TestParseHEVCConfigRealStream(t *testing.T) {
	cfg, err := hex.DecodeString(realHVCC)
	if err != nil {
		t.Fatal(err)
	}
	f, err := ParseHEVCConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if f.Width != 2560 || f.Height != 1440 || f.Profile != "Main" || f.Level != "5.0" || f.BitDepth != 8 {
		t.Fatalf("unexpected format %+v", f)
	}
}

func TestParseHEVCConfigRejectsGarbage(t *testing.T) {
	cfg, _ := hex.DecodeString(realHVCC)
	for name, bad := range map[string][]byte{
		"empty":       nil,
		"short":       cfg[:10],
		"wrong ver":   append([]byte{9}, cfg[1:]...),
		"cut in SPS":  cfg[:60],
		"zeroed body": append(append([]byte{}, cfg[:23]...), make([]byte, 40)...),
	} {
		if _, err := ParseHEVCConfig(bad); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func FuzzParseHEVCConfig(f *testing.F) {
	cfg, _ := hex.DecodeString(realHVCC)
	f.Add(cfg)
	f.Fuzz(func(t *testing.T, b []byte) {
		fm, err := ParseHEVCConfig(b)
		if err == nil && (fm.Width <= 0 || fm.Height <= 0) {
			t.Fatalf("success with implausible size %+v", fm)
		}
	})
}
