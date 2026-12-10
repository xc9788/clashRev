package region

import "testing"

func TestInfer(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{"🇭🇰 香港 01", "HK"},
		{"Hong Kong IPLC", "HK"},
		{"🇯🇵 东京 02", "JP"},
		{"Singapore Premium", "SG"},
		{"US Los Angeles", "US"},
		{"白俄罗斯 Minsk", "BY"},
		{"俄罗斯 Moscow", "RU"},
		{"印度尼西亚 雅加达", "ID"},
		{"印度 Mumbai", "IN"},
		{"中国香港 中转", "HK"},
		{"中国台湾 Hinet", "TW"},
		{"Finland Helsinki", "FI"},
		{"Germany Frankfurt", "DE"},
		{"RUS", "XX"},
		{"官网 / 剩余流量", "XX"},
		{"🇹🇼 台北", "TW"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Infer(test.name).Code; got != test.want {
				t.Fatalf("Infer(%q) = %s, want %s", test.name, got, test.want)
			}
		})
	}
}

func TestByCode(t *testing.T) {
	if got := ByCode("jp"); got.Name != "日本" || got.Flag != "🇯🇵" {
		t.Fatalf("ByCode(jp) = %#v", got)
	}
	if got := ByCode("zz"); got.Code != "XX" {
		t.Fatalf("unknown code = %#v", got)
	}
}

func TestAllCountries(t *testing.T) {
	countries := AllCountries()
	if len(countries) < 30 {
		t.Fatalf("only %d countries", len(countries))
	}
	seen := map[string]bool{}
	for _, country := range countries {
		if seen[country.Code] {
			t.Fatalf("duplicate country %s", country.Code)
		}
		seen[country.Code] = true
	}
}
