package tray

import "testing"

func TestResolveTrayLanguageAndStrings(t *testing.T) {
	cases := []struct {
		setting  string
		osLocale string
		want     string
	}{
		{"en", "zh-TW", "en"},
		{"zh-CN", "en-US", "zh-CN"},
		{"zh-TW", "en-US", "zh-TW"},
		{"", "zh-TW", "zh-TW"},
		{"", "zh-HK", "zh-TW"},
		{"", "zh-CN", "zh-CN"},
		{"", "zh-SG", "zh-CN"},
		{"", "en-US", "en"},
		{"", "ja-JP", "en"},
		{"", "", "en"},
	}
	for _, tc := range cases {
		if got := resolveTrayLanguage(tc.setting, tc.osLocale); got != tc.want {
			t.Errorf("resolveTrayLanguage(%q, %q) = %q, want %q", tc.setting, tc.osLocale, got, tc.want)
		}
	}

	for _, lang := range []string{"en", "zh-CN", "zh-TW"} {
		s := stringsForLanguage(lang)
		if s.Open == "" || s.Quit == "" || s.RemoteControlOn == "" || s.ForceDERP == "" || s.Autostart == "" {
			t.Fatalf("incomplete tray strings for %q: %+v", lang, s)
		}
	}
}
