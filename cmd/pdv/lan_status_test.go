package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsPrivateLANIPv4(t *testing.T) {
	tests := []struct {
		name string
		ip   string
		want bool
	}{
		{name: "RFC1918 10/8", ip: "10.20.30.40", want: true},
		{name: "RFC1918 172.16/12", ip: "172.20.1.2", want: true},
		{name: "RFC1918 192.168/16", ip: "192.168.1.10", want: true},
		{name: "public IPv4", ip: "8.8.8.8", want: false},
		{name: "link local", ip: "169.254.10.2", want: false},
		{name: "loopback", ip: "127.0.0.1", want: false},
		{name: "unspecified", ip: "0.0.0.0", want: false},
		{name: "outside private 172 range", ip: "172.32.0.1", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isPrivateLANIPv4(net.ParseIP(tt.ip).To4()); got != tt.want {
				t.Fatalf("isPrivateLANIPv4(%s) = %v, want %v", tt.ip, got, tt.want)
			}
		})
	}
	if isPrivateLANIPv4(nil) {
		t.Fatal("nil IP must not be considered a private LAN address")
	}
}

func TestNetworkInfoGET(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/network", nil)
	rec := httptest.NewRecorder()
	networkInfo(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, want %d", rec.Code, http.StatusOK)
	}
	var payload struct {
		Status    string       `json:"status"`
		MDNSURL   string       `json:"mdns_url"`
		Port      string       `json:"port"`
		Addresses []lanAddress `json:"addresses"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if payload.Status != "ok" || payload.MDNSURL != "http://markyspdv.local:2222" || payload.Port != "2222" {
		t.Fatalf("unexpected network response: %+v", payload)
	}
}

func TestNetworkInfoRejectsNonGET(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/network", nil)
	rec := httptest.NewRecorder()
	networkInfo(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if rec.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("Allow header = %q, want GET", rec.Header().Get("Allow"))
	}
}

func TestNetworkQRGeneratesPNGForPrivateIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/network/qr?ip=192.168.1.20", nil)
	rec := httptest.NewRecorder()
	networkQR(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET QR status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q, want image/png", got)
	}
	if len(rec.Body.Bytes()) < 100 {
		t.Fatalf("QR PNG unexpectedly small: %d bytes", rec.Body.Len())
	}
}

func TestNetworkQRRejectsPublicIP(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/network/qr?ip=8.8.8.8", nil)
	rec := httptest.NewRecorder()
	networkQR(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("public IP status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
}
