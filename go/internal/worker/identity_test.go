package worker

import "testing"

func TestNormalizeWhatsAppIdentityUsesPhoneOrJID(t *testing.T) {
	cases := map[string]struct {
		phone string
		jid   string
		want  string
	}{
		"phone with plus": {phone: "+84 909 000 001", want: "84909000001"},
		"jid only":        {jid: "84909000001:12@s.whatsapp.net", want: "84909000001"},
		"jid wins":        {phone: "0909000001", jid: "84909000001@s.whatsapp.net", want: "84909000001"},
		"empty":           {},
	}
	for name, testCase := range cases {
		if got := normalizeWhatsAppIdentity(testCase.phone, testCase.jid); got != testCase.want {
			t.Fatalf("%s: got %q want %q", name, got, testCase.want)
		}
	}
}

func TestHeartbeatCarriesPlatformIdentity(t *testing.T) {
	st := &state{instanceID: "z1", platform: "zalo"}
	st.setIdentity("zalo-user-1", "Nguyễn A", "0909000001")
	payload := st.heartbeatPayload()
	identity, ok := payload["platform_identity"].(map[string]any)
	if !ok {
		t.Fatalf("platform_identity = %#v", payload["platform_identity"])
	}
	if identity["key"] != "zalo-user-1" || identity["display_name"] != "Nguyễn A" || identity["phone"] != "0909000001" {
		t.Fatalf("identity = %#v", identity)
	}
}
