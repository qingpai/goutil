package storage

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func uploadHeader(t *testing.T) *multipart.FileHeader {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, err := w.CreateFormFile("upfile", "picture.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write([]byte("test image content")); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", &body)
	r.Header.Set("Content-Type", w.FormDataContentType())
	if err = r.ParseMultipartForm(1024); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.MultipartForm.RemoveAll() })
	return r.MultipartForm.File["upfile"][0]
}

func TestQpfsProviderContract(t *testing.T) {
	key := "13/optometry/2025/06/22/检查 +%图片.png"
	fullKey := "erpcdc/" + key
	secret := "test-app-secret-0123456789abcdef0123456789"
	calls := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		if r.URL.Path != "/v1/get" {
			raw := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			claims := &jwt.RegisteredClaims{}
			parsed, err := jwt.ParseWithClaims(raw, claims, func(*jwt.Token) (interface{}, error) { return []byte(secret), nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithAudience("qpfs"), jwt.WithSubject("qpfs-api"), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
			if err != nil || !parsed.Valid || claims.Issuer != "clinic" {
				t.Error("invalid API JWT")
				w.WriteHeader(401)
				return
			}
		} else if r.Header.Get("Authorization") != "" {
			t.Error("API credential sent to download endpoint")
		}
		switch r.URL.Path {
		case "/v1/upload":
			if r.Method != "POST" || r.URL.Query().Get("bucket") != "erpcdc" || r.URL.Query().Get("objectKey") != key {
				t.Error("upload key changed")
			}
			if err := r.ParseMultipartForm(1024); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer r.MultipartForm.RemoveAll()
			f, _, err := r.FormFile("upfile")
			if err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			defer f.Close()
			data, err := io.ReadAll(f)
			if err != nil || string(data) != "test image content" {
				t.Error("upload corrupted")
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"code": 0, "data": map[string]string{"key": fullKey}})
		case "/v1/url":
			if r.URL.Query().Get("key") != fullKey {
				t.Error("signing key changed")
			}
			if v := r.URL.Query().Get("expires"); v != "86400" && v != "60" {
				t.Errorf("duration is not seconds: %s", v)
			}
			json.NewEncoder(w).Encode(map[string]interface{}{"code": 0, "data": map[string]string{"key": fullKey, "token": "signed+/token="}})
		case "/v1/get":
			if r.URL.Query().Get("key") != fullKey || r.URL.Query().Get("token") != "signed+/token=" {
				t.Error("download query changed")
			}
			w.Write([]byte("download content"))
		case "/v1/delete":
			if r.Method != "POST" || r.URL.Query().Get("key") != fullKey {
				t.Error("delete key changed")
			}
			w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	provider, err := NewProvider("qpfs", srv.URL, "clinic", secret, "erpcdc")
	if err != nil {
		t.Fatal(err)
	}
	uploaded, err := provider.PutObject(key, uploadHeader(t))
	if err != nil {
		t.Fatal(err)
	}
	if uploaded.Key != key || uploaded.Bucket != "erpcdc" {
		t.Fatal("business key changed")
	}
	signed, err := provider.SignUrl(key, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Path != "/v1/get" || signed.Query().Get("key") != fullKey {
		t.Fatal("incorrect public URL")
	}
	data, err := provider.GetObject(key)
	if err != nil || string(data) != "download content" {
		t.Fatalf("get: %s %v", data, err)
	}
	if err := provider.RemoveObject(key); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/upload", "/v1/url", "/v1/get", "/v1/delete"} {
		if calls[path] == 0 {
			t.Errorf("not called: %s", path)
		}
	}
}

func TestQpfsRejectsBadResponsesAndUnsafeKeys(t *testing.T) {
	for _, response := range []string{`{}`, `{"code":1,"data":{}}`, `{"code":0,"data":{"key":"wrong","token":"token"}}`, `{"code":0,"data":{"key":"erpcdc/a.png"}}`, `not JSON`} {
		t.Run(response, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(response)) }))
			defer s.Close()
			q := NewQpfs(s.URL, "app", "secret", "erpcdc")
			if _, err := q.SignUrl("a.png", time.Hour); err == nil {
				t.Fatal("bad response accepted")
			}
		})
	}
	q := NewQpfs("http://127.0.0.1:1", "app", "secret", "erpcdc")
	for _, key := range []string{"", ".", "../a.png", "/a.png", "a//b.png", "a\\b.png", "a\nb.png"} {
		if _, err := q.objectKey(key); err == nil {
			t.Fatalf("unsafe key accepted: %q", key)
		}
	}
	if _, err := q.SignUrl("a.png", 0); err == nil {
		t.Fatal("zero duration accepted")
	}
	if _, err := NewProvider("unknown", "", "", "", ""); err == nil {
		t.Fatal("unknown backend accepted")
	}
}

func TestQpfsDoesNotLeakTokensOnDownloadFailure(t *testing.T) {
	q := NewQpfs("http://127.0.0.1:1", "app", "secret", "erpcdc")
	_, err := q.request("GET", "get", url.Values{"token": {"SECRET_TOKEN"}}, nil, "", false)
	if err == nil || strings.Contains(err.Error(), "SECRET_TOKEN") {
		t.Fatalf("unsafe error: %v", err)
	}
}
