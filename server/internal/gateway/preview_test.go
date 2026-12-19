package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPreviewCrossOrigin(t *testing.T) {
	const host = "5173-ins_01j9z3k6x8q2w5e7r9t1y3u5i7.preview.example.com"
	sibling := "https://5173-ins_01j9z3k6x8q2w5e7r9t1y3u5i8.preview.example.com"
	tests := []struct {
		name    string
		method  string
		headers map[string]string
		want    bool
	}{
		{"safe GET from a sibling preview", http.MethodGet, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": sibling}, false},
		{"POST without browser headers", http.MethodPost, nil, false},
		{"same-origin POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://" + host}, false},
		{"POST from a sibling preview", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site", "Origin": sibling}, true},
		{"cross-site POST", http.MethodPost, map[string]string{"Sec-Fetch-Site": "cross-site"}, true},
		{"POST with a foreign Origin only", http.MethodDelete, map[string]string{"Origin": sibling}, true},
		{"POST with an opaque Origin", http.MethodPost, map[string]string{"Origin": "null"}, true},
		{"POST with the own Origin only", http.MethodPut, map[string]string{"Origin": "https://" + host}, false},
		{"WebSocket from a sibling preview", http.MethodGet, map[string]string{"Upgrade": "websocket", "Origin": sibling}, true},
		{"same-origin WebSocket", http.MethodGet, map[string]string{"Upgrade": "websocket", "Origin": "https://" + host}, false},
		{"CORS GET from sibling preview", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": "same-site", "Origin": sibling}, true},
		{"CORS GET from cross-site", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": "cross-site"}, true},
		{"same-origin CORS GET", http.MethodGet, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": "same-origin"}, false},
		{"scheme mismatch POST", http.MethodPost, map[string]string{"Origin": "http://" + host}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(tt.method, "https://"+host+"/", nil)
			for k, v := range tt.headers {
				r.Header.Set(k, v)
			}
			if got := previewCrossOriginForScheme(r, "https"); got != tt.want {
				t.Fatalf("previewCrossOriginForScheme = %v, want %v", got, tt.want)
			}
		})
	}
}
