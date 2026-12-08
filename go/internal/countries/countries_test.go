package countries

import "testing"

func TestCountryListIsCompleteAndLookupIsCaseInsensitive(t *testing.T) {
	all := All()
	if len(all) < 190 {
		t.Fatalf("country count = %d, want at least 190", len(all))
	}
	seen := map[string]bool{}
	for _, country := range all {
		if country.Code == "" || country.Name == "" || country.LanguageName == "" {
			t.Fatalf("incomplete country: %#v", country)
		}
		if seen[country.Code] {
			t.Fatalf("duplicate country code %q", country.Code)
		}
		seen[country.Code] = true
	}
	vietnam, ok := ByCode("vn")
	if !ok || vietnam.Name != "Việt Nam" || vietnam.LanguageName != "Vietnamese" {
		t.Fatalf("ByCode(VN) = %#v/%v", vietnam, ok)
	}
	france, ok := ByCode("FR")
	if !ok || france.LanguageName != "French" {
		t.Fatalf("ByCode(FR) = %#v/%v", france, ok)
	}
	if LanguageCode("VN") != "vie" || LanguageName("FR") != "French" {
		t.Fatalf("language helpers = %q/%q", LanguageCode("VN"), LanguageName("FR"))
	}
}
