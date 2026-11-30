package cmd

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

const specWithLocale = specBothPortsSet + `locale:
  provider: icu
  icu_locale: de-DE
`

// TestCreateRefusesLocaleOnOldServer: a server below 1.0 drops locale
// without an error, so create must refuse before the POST. A server
// at 1.0, or one whose version cannot be read, gets the POST.
func TestCreateRefusesLocaleOnOldServer(t *testing.T) {
	for _, tc := range []struct {
		name, spec, version string
		refused, posted     bool
	}{
		{"0.10 with locale", specWithLocale, "v0.10.0", true, false},
		{"1.0 rc with locale", specWithLocale, "v1.0.0-rc.1", false, true},
		{"dev build with locale", specWithLocale, "dev", false, true},
		{"0.10 without locale", specBothPortsSet, "v0.10.0", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, out, _ := newTestRuntime(t, "", "text")
			posted := false
			url := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/v1/version":
					_, _ = io.WriteString(w,
						`{"version":"`+tc.version+`"}`)
				case r.Method == http.MethodPost &&
					strings.HasPrefix(r.URL.Path, "/v1/databases"):
					posted = true
					_, _ = io.WriteString(w, createResp)
				default:
					_, _ = io.WriteString(w, `{"hosts":[]}`)
				}
			})
			err := runControlplane(t, rt, out, url, "database", "create",
				"storefront", "-f", writeSpecFile(t, tc.spec))
			if tc.refused {
				requireUsageError(t, err)
				if !strings.Contains(err.Error(), "needs Control Plane 1.0.0") {
					t.Errorf("err = %v", err)
				}
			} else if err != nil {
				t.Fatalf("create: %v", err)
			}
			if posted != tc.posted {
				t.Errorf("posted = %v, want %v", posted, tc.posted)
			}
		})
	}
}
