package internal

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/izenadns/izena-connector-interface/connector"
)

func TestProviderUsesNormalizedSettingsAndConnectionSecret(t *testing.T) {
	const key = "fixture-key"
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/proxy/api/v1/servers/fixture" || r.Header.Get("X-API-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"daemon_type":"authoritative","version":"5.1.0"}`))
	}))
	defer upstream.Close()

	var provider connector.Provider = NewProvider(NewClient)
	raw := map[string]string{baseURLKey: upstream.URL + "/proxy/", serverIDKey: "fixture"}
	prepared, err := provider.PrepareSettings(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	settings := prepared.Settings
	if settings[baseURLKey] != upstream.URL+"/proxy" || raw[baseURLKey] != upstream.URL+"/proxy/" {
		t.Fatal("normalization must preserve the proxy prefix and leave input unchanged")
	}
	client, err := provider.Connect(connector.ConnectionConfig{
		Settings: settings,
		Secrets:  map[string]string{credentialKey: key},
	})
	if err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 {
		t.Fatal("client construction contacted the upstream server")
	}
	profile, err := client.Probe(t.Context())
	if err != nil || profile.DaemonType != "Authoritative" || profile.Version != "5.1.0" || requests.Load() != 1 {
		t.Fatalf("Probe() = %+v, %v, %d requests", profile, err, requests.Load())
	}
}

func TestPowerDNSTargetKeyUsesCanonicalURL(t *testing.T) {
	provider := NewProvider(NewClient)
	key := func(baseURL, serverID string) string {
		t.Helper()
		prepared, err := provider.PrepareSettings(t.Context(), map[string]string{baseURLKey: baseURL, serverIDKey: serverID})
		if err != nil {
			t.Fatal(err)
		}
		if prepared.Settings[baseURLKey]+"\n"+serverID != prepared.TargetKey {
			t.Fatal("saved endpoint and target key disagree")
		}
		return prepared.TargetKey
	}

	for _, test := range []struct {
		canonical string
		alias     string
	}{
		{"https://dns.example.test/Proxy", "HTTPS://DNS.Example.Test:0443/Proxy/"},
		{"http://dns.example.test", "http://DNS.Example.Test:80/"},
		{"http://127.0.0.1:8081", "http://１２７。０。０。１:08081"},
		{"http://[2001:db8::1]", "http://[2001:0DB8:0:0:0:0:0:1]:80/"},
		{"http://[fe80::1%25Local]:8081", "http://[FE80:0000::1%25Local]:08081/"},
	} {
		want := test.canonical + "\nfixture"
		if primary, alias := key(test.canonical, "fixture"), key(test.alias, "fixture"); primary != want || alias != want {
			t.Errorf("keys for %q and %q = %q and %q; want %q", test.canonical, test.alias, primary, alias, want)
		}
	}

	base := key("https://dns.example.test/Proxy", "fixture")
	for _, other := range []string{
		key("https://dns.example.test/Proxy", "other"),
		key("https://dns.example.test/proxy", "fixture"),
		key("https://dns.example.test:8443/Proxy", "fixture"),
		key("http://dns.example.test:443/Proxy", "fixture"),
	} {
		if other == base {
			t.Errorf("distinct upstream resolved to the same key %q", base)
		}
	}
}

func TestPowerDNSInternationalizedEndpointMatchesTargetKey(t *testing.T) {
	for _, test := range []struct {
		name     string
		input    string
		endpoint string
	}{
		{"Unicode label", "https://Bücher.example:443/Proxy/", "https://xn--bcher-kva.example/Proxy"},
		{"ASCII label", "https://xn--bcher-kva.example/Proxy", "https://xn--bcher-kva.example/Proxy"},
		{"capital dotted I", "https://İ.example", "https://xn--i-9bb.example"},
		{"ASCII i", "https://i.example", "https://i.example"},
	} {
		t.Run(test.name, func(t *testing.T) {
			provider := NewProvider(NewClient)
			settings := map[string]string{baseURLKey: test.input, serverIDKey: "fixture"}
			prepared, err := provider.PrepareSettings(t.Context(), settings)
			if err != nil {
				t.Fatal(err)
			}
			if got := prepared.Settings[baseURLKey]; got != test.endpoint {
				t.Errorf("prepared endpoint = %q, want %q", got, test.endpoint)
			}
			if want := test.endpoint + "\nfixture"; prepared.TargetKey != want {
				t.Errorf("target key = %q, want %q", prepared.TargetKey, want)
			}
			// Existing connection settings can still contain the original spelling.
			client, err := NewClient(Config{BaseURL: test.input, ServerID: "fixture"})
			if err != nil {
				t.Fatal(err)
			}
			if got := client.baseURL.String(); got != test.endpoint {
				t.Errorf("HTTP endpoint = %q, want %q", got, test.endpoint)
			}
		})
	}
}
