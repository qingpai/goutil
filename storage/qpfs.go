package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
)

// Qpfs adapts business object keys to QPFS's bucket-prefixed keys.
// Endpoint is an HTTP(S) base URL, optionally including a reverse-proxy prefix.
// AppSecret is used only to authenticate API calls; download tokens come from QPFS.
type Qpfs struct {
	Endpoint   string
	AppID      string
	AppSecret  string
	BucketName string
	HTTPClient *http.Client
}

func NewQpfs(endpoint, appID, appSecret, bucketName string) *Qpfs {
	return &Qpfs{Endpoint: endpoint, AppID: appID, AppSecret: appSecret, BucketName: bucketName,
		HTTPClient: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

var _ Provider = (*Qpfs)(nil)

func (q *Qpfs) objectKey(key string) (string, error) {
	if q.BucketName == "" || strings.ContainsAny(q.BucketName, `/\\:`) || strings.HasPrefix(q.BucketName, ".") || !fs.ValidPath(q.BucketName) {
		return "", errors.New("invalid QPFS bucket")
	}
	if !fs.ValidPath(key) || key == "." || strings.ContainsAny(key, `\\:`) || strings.ContainsFunc(key, unicode.IsControl) {
		return "", errors.New("invalid QPFS object key")
	}
	return q.BucketName + "/" + key, nil
}

func (q *Qpfs) endpoint(operation string, values url.Values) (*url.URL, error) {
	u, err := url.Parse(q.Endpoint)
	if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("QPFS endpoint must be an HTTP(S) base URL without credentials, query or fragment")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/" + operation
	u.RawPath = ""
	u.RawQuery = values.Encode()
	return u, nil
}

func (q *Qpfs) request(method, operation string, values url.Values, body io.Reader, contentType string, authenticated bool) (*http.Response, error) {
	u, err := q.endpoint(operation, values)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(method, u.String(), body)
	if err != nil {
		return nil, errors.New("cannot construct QPFS request")
	}
	if authenticated {
		if q.AppID == "" || q.AppSecret == "" {
			return nil, errors.New("QPFS app credentials are required")
		}
		now := time.Now()
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{
			Issuer: q.AppID, Subject: "qpfs-api", Audience: jwt.ClaimStrings{"qpfs"},
			IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Minute)),
		}).SignedString([]byte(q.AppSecret))
		if err != nil {
			return nil, errors.New("cannot sign QPFS API token")
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := q.HTTPClient
	if client == nil {
		client = NewQpfs("", "", "", "").HTTPClient
	}
	resp, err := client.Do(req)
	// net/http errors include the URL, which may contain a download token.
	if err != nil {
		return nil, errors.New("QPFS request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("QPFS %s failed (HTTP %d)", operation, resp.StatusCode)
	}
	return resp, nil
}

type qpfsEnvelope struct {
	Code int `json:"code"`
	Data struct {
		Key       string `json:"key"`
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expiresAt"`
	} `json:"data"`
}

func decodeQpfs(resp *http.Response) (*qpfsEnvelope, error) {
	defer resp.Body.Close()
	var result qpfsEnvelope
	// Decode a pointer code separately so missing code cannot masquerade as success.
	var envelope struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&envelope); err != nil || envelope.Code == nil || *envelope.Code != 0 {
		return nil, errors.New("QPFS returned an invalid or unsuccessful response")
	}
	if err := json.Unmarshal(envelope.Data, &result.Data); err != nil {
		return nil, errors.New("QPFS returned invalid data")
	}
	return &result, nil
}

func (q *Qpfs) PutObject(key string, header *multipart.FileHeader) (*UploadInfo, error) {
	fullKey, err := q.objectKey(key)
	if err != nil {
		return nil, err
	}
	if header == nil {
		return nil, errors.New("upload file is required")
	}
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, writer := io.Pipe()
	multipartWriter := multipart.NewWriter(writer)
	done := make(chan error, 1)
	go func() {
		part, err := multipartWriter.CreateFormFile("upfile", header.Filename)
		if err == nil {
			_, err = io.Copy(part, file)
		}
		if err == nil {
			err = multipartWriter.Close()
		}
		writer.CloseWithError(err)
		done <- err
	}()
	resp, requestErr := q.request(http.MethodPost, "upload", url.Values{"bucket": {q.BucketName}, "objectKey": {key}}, reader, multipartWriter.FormDataContentType(), true)
	reader.CloseWithError(io.ErrClosedPipe)
	writeErr := <-done
	if requestErr != nil {
		return nil, requestErr
	}
	if writeErr != nil {
		resp.Body.Close()
		return nil, errors.New("failed to stream QPFS upload")
	}
	result, err := decodeQpfs(resp)
	if err != nil {
		return nil, err
	}
	if result.Data.Key != fullKey {
		return nil, errors.New("QPFS did not preserve the requested object key; upgrade QPFS to support objectKey")
	}
	return &UploadInfo{Bucket: q.BucketName, Key: key, FileName: header.Filename}, nil
}

func (q *Qpfs) SignUrl(key string, duration time.Duration) (*url.URL, error) {
	fullKey, err := q.objectKey(key)
	if err != nil {
		return nil, err
	}
	seconds := int64(duration / time.Second)
	if seconds <= 0 {
		return nil, errors.New("QPFS URL duration must be at least one second")
	}
	resp, err := q.request(http.MethodGet, "url", url.Values{"key": {fullKey}, "expires": {fmt.Sprint(seconds)}}, nil, "", true)
	if err != nil {
		return nil, err
	}
	result, err := decodeQpfs(resp)
	if err != nil {
		return nil, err
	}
	if result.Data.Key != fullKey || result.Data.Token == "" {
		return nil, errors.New("QPFS returned an invalid file signature")
	}
	return q.endpoint("get", url.Values{"key": {fullKey}, "token": {result.Data.Token}})
}

func (q *Qpfs) GetObject(key string) ([]byte, error) {
	signed, err := q.SignUrl(key, time.Minute)
	if err != nil {
		return nil, err
	}
	resp, err := q.request(http.MethodGet, "get", signed.Query(), nil, "", false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

func (q *Qpfs) RemoveObject(key string) error {
	fullKey, err := q.objectKey(key)
	if err != nil {
		return err
	}
	resp, err := q.request(http.MethodPost, "delete", url.Values{"key": {fullKey}}, nil, "", true)
	if err != nil {
		return err
	}
	_, err = decodeQpfs(resp)
	return err
}
