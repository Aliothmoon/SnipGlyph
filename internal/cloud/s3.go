// Package cloud provides pure-Go AWS Signature Version 4 S3-compatible object upload
// (Cloudflare R2, Aliyun OSS, Tencent COS, MinIO, AWS S3) with zero third-party SDK bloat.
package cloud

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"SnipGlyph/internal/netx"
	"SnipGlyph/internal/save"
)

type Profile struct {
	ID           string
	Name         string
	Endpoint     string
	Region       string
	Bucket       string
	AccessKey    string
	SecretKey    string
	SessionToken string
	KeyPrefix    string
	CDNBaseURL   string
	PathStyle    bool
	CopyFormat   string // "url" or "markdown"
}

func (p Profile) Validate() error {
	if strings.TrimSpace(p.Endpoint) == "" {
		return errors.New("cloud: endpoint is required")
	}
	if strings.TrimSpace(p.Bucket) == "" {
		return errors.New("cloud: bucket is required")
	}
	if strings.TrimSpace(p.AccessKey) == "" || strings.TrimSpace(p.SecretKey) == "" {
		return errors.New("cloud: access key and secret key are required")
	}
	return nil
}

func BuildObjectURL(p Profile, objectKey string) (uploadURL, publicURL string, err error) {
	ep := strings.TrimSpace(p.Endpoint)
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("cloud: invalid endpoint %q", p.Endpoint)
	}
	bucket := strings.Trim(strings.TrimSpace(p.Bucket), "/")
	prefix := strings.Trim(strings.TrimSpace(p.KeyPrefix), "/")
	key := strings.TrimLeft(strings.TrimSpace(objectKey), "/")
	if prefix != "" {
		key = prefix + "/" + key
	}
	encodedKey := encodeS3Path(key)

	cleanKey := strings.TrimLeft(path.Clean("/"+key), "/")
	if p.PathStyle {
		basePath := strings.TrimRight(u.Path, "/")
		u.Path = basePath + "/" + bucket + "/" + cleanKey
		u.RawPath = basePath + "/" + encodeS3Segment(bucket) + "/" + encodedKey
	} else {
		u.Host = bucket + "." + u.Host
		basePath := strings.TrimRight(u.Path, "/")
		u.Path = basePath + "/" + cleanKey
		u.RawPath = basePath + "/" + encodedKey
	}
	uploadURL = u.String()

	if cdn := strings.TrimRight(strings.TrimSpace(p.CDNBaseURL), "/"); cdn != "" {
		publicURL = cdn + "/" + encodedKey
	} else {
		publicURL = uploadURL
	}
	return uploadURL, publicURL, nil
}

func FormatCopyLink(publicURL, format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "markdown", "md":
		return fmt.Sprintf("![](%s)", publicURL)
	default:
		return publicURL
	}
}

func SignRequestV4(req *http.Request, payloadSHA256 string, now time.Time, accessKey, secretKey, sessionToken, region string) {
	if region == "" {
		region = "auto"
	}
	t := now.UTC()
	amzDate := t.Format("20060102T150405Z")
	dateStamp := t.Format("20060102")

	host := req.Host
	if host == "" {
		host = req.URL.Host
	}
	req.Header.Set("Host", host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadSHA256)
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
	}

	canonicalURI := req.URL.RawPath
	if canonicalURI == "" {
		canonicalURI = encodeS3Path(strings.TrimLeft(req.URL.Path, "/"))
		if !strings.HasPrefix(canonicalURI, "/") {
			canonicalURI = "/" + canonicalURI
		}
	}
	if !strings.HasPrefix(canonicalURI, "/") {
		canonicalURI = "/" + canonicalURI
	}

	canonicalQuery := buildCanonicalQuery(req.URL.Query())

	headerMap := map[string]string{
		"host":                 strings.TrimSpace(host),
		"x-amz-content-sha256": payloadSHA256,
		"x-amz-date":           amzDate,
	}
	if sessionToken != "" {
		headerMap["x-amz-security-token"] = strings.TrimSpace(sessionToken)
	}
	if ct := strings.TrimSpace(req.Header.Get("Content-Type")); ct != "" {
		headerMap["content-type"] = ct
	}
	keys := make([]string, 0, len(headerMap))
	for k := range headerMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(headerMap[k])
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonicalReq := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadSHA256,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalReq)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaders, signature)
	req.Header.Set("Authorization", auth)
}

type progressReader struct {
	r          io.Reader
	total      int64
	read       int64
	onProgress func(float64)
}

func (pr *progressReader) Read(p []byte) (int, error) {
	n, err := pr.r.Read(p)
	if n > 0 {
		pr.read += int64(n)
		if pr.onProgress != nil && pr.total > 0 {
			pr.onProgress(float64(pr.read) / float64(pr.total))
		}
	}
	return n, err
}

func UploadBytes(ctx context.Context, p Profile, objectKey, contentType string, data []byte, proxySetting string, onProgress func(pct float64)) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	uploadURL, publicURL, err := BuildObjectURL(p, objectKey)
	if err != nil {
		return "", err
	}
	client, err := netx.Client(proxySetting)
	if err != nil {
		return "", err
	}
	payloadHash := sha256Hex(data)
	body := io.Reader(bytes.NewReader(data))
	if onProgress != nil {
		body = &progressReader{r: bytes.NewReader(data), total: int64(len(data)), onProgress: onProgress}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(data))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	req.Header.Set("Content-Type", contentType)
	SignRequestV4(req, payloadHash, time.Now(), p.AccessKey, p.SecretKey, p.SessionToken, p.Region)

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("S3 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if onProgress != nil {
		onProgress(1.0)
	}
	return publicURL, nil
}

func UploadImage(ctx context.Context, p Profile, img *image.NRGBA, filename, proxySetting string, onProgress func(stage string, pct float64)) (string, error) {
	if img == nil || img.Bounds().Empty() {
		return "", errors.New("cloud: empty image")
	}
	if onProgress != nil {
		onProgress("encode", 0)
	}
	data, err := save.Encode(img, save.FormatPNG, save.EncodeOptions{})
	if err != nil {
		return "", err
	}
	if onProgress != nil {
		onProgress("encode", 1)
	}
	if strings.TrimSpace(filename) == "" {
		filename = fmt.Sprintf("snipglyph_%s.png", time.Now().Format("20060102_150405"))
	}
	return UploadBytes(ctx, p, filename, "image/png", data, proxySetting, func(pct float64) {
		if onProgress != nil {
			onProgress("upload", pct)
		}
	})
}

func TestProfile(ctx context.Context, p Profile, proxySetting string) error {
	probeKey := fmt.Sprintf(".snipglyph_probe_%d.txt", time.Now().UnixNano())
	if _, err := UploadBytes(ctx, p, probeKey, "text/plain", []byte("snipglyph-probe"), proxySetting, nil); err != nil {
		return err
	}
	uploadURL, _, err := BuildObjectURL(p, probeKey)
	if err != nil {
		return nil
	}
	client, err := netx.Client(proxySetting)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, uploadURL, nil)
	if err != nil {
		return nil
	}
	SignRequestV4(req, sha256Hex(nil), time.Now(), p.AccessKey, p.SecretKey, p.SessionToken, p.Region)
	resp, err := client.Do(req)
	if err == nil && resp != nil {
		resp.Body.Close()
	}
	return nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

func encodeS3Path(p string) string {
	clean := path.Clean("/" + p)
	clean = strings.TrimLeft(clean, "/")
	if clean == "." || clean == "" {
		return ""
	}
	parts := strings.Split(clean, "/")
	for i, seg := range parts {
		parts[i] = encodeS3Segment(seg)
	}
	return strings.Join(parts, "/")
}

func encodeS3Segment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func buildCanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, encodeS3Segment(k)+"="+encodeS3Segment(v))
		}
	}
	return strings.Join(parts, "&")
}
