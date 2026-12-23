package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
)

// normalize turns what someone typed into the controller's origin.
func normalize(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("enter the controller's address")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(u.Host, " \t\"'<>\\") {
		return "", errors.New("that doesn't look like an address, such as https://den.example.com")
	}
	host := strings.ToLower(u.Host)
	switch u.Scheme {
	case "https":
		host = strings.TrimSuffix(host, ":443")
	case "http":
		// Browsers treat this computer as safe without https.
		ip, _ := netip.ParseAddr(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && !ip.IsLoopback() {
			return "", errors.New("use an https address: with http, others on your network could read your password")
		}
	default:
		return "", errors.New("the address has to start with https://")
	}
	return u.Scheme + "://" + host, nil
}

// result says what answered at an address.
type result struct {
	// State is ok, offline, cert (not trusted here), refused, other or error.
	State    string `json:"state"`
	Message  string `json:"message"`
	Passkeys bool   `json:"passkeys"`
}

func probe(ctx context.Context, tc *tls.Config, origin string) result {
	c := http.Client{
		Transport:     &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tc, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, "GET", origin+"/api/status", nil)
	if err != nil {
		return result{State: "error", Message: err.Error()}
	}
	res, err := c.Do(req)
	if err != nil {
		var bad *tls.CertificateVerificationError
		switch {
		case errors.As(err, &bad):
			return result{State: "cert", Message: "This computer doesn't trust the certificate at that address, so passkeys won't work there. If the controller made its own certificate, you can open it anyway and accept your browser's warning."}
		case errors.Is(err, http.ErrSchemeMismatch):
			return result{State: "other", Message: "Something answered there, but not over https. Check the port."}
		}
		return result{State: "offline", Message: "The controller can't be reached. Check the address, and your network or VPN."}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		var st struct {
			NeedsSetup *bool `json:"needsSetup"`
			Passkeys   bool  `json:"passkeys"`
		}
		if json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&st) == nil && st.NeedsSetup != nil {
			return result{State: "ok", Passkeys: st.Passkeys}
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return result{State: "refused", Message: fmt.Sprintf("Something in front of the controller refused this computer (error %d). Check your reverse proxy's access list.", res.StatusCode)}
	case http.StatusMisdirectedRequest:
		return result{State: "refused", Message: "The controller doesn't answer to this name. Use the address in its DEN_URL setting."}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return result{State: "offline", Message: fmt.Sprintf("Your reverse proxy answered, but the controller behind it didn't (error %d).", res.StatusCode)}
	}
	return result{State: "other", Message: "Something answered there, but it isn't Den Controller. Check the address and the port."}
}
