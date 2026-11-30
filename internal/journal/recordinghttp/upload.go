package recordinghttp

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tellyouwhat/backend/internal/attestation"
	"github.com/tellyouwhat/backend/internal/journal/voice"
)

const UploadTokenHeader = "X-Journal-Recording-Upload-Token"

type UploadGrant struct {
	Owner           attestation.Principal
	ID, Hash        string
	Style           string
	Bytes           int64
	Issued, Expires time.Time
}

func (h *Handler) UseUploadSecret(secret []byte) { h.uploadSecret = append([]byte(nil), secret...) }

var uploadStyle = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func (h *Handler) IssueUpload(owner attestation.Principal, id, hash string, size int64, style string) (string, time.Time, error) {
	digest, err := hex.DecodeString(hash)
	if len(h.uploadSecret) < 32 || owner.AppID != "journal" || owner.KeyID == "" || owner.DeviceID == "" ||
		uuid.Validate(id) != nil || err != nil || len(digest) != sha256.Size || hash != strings.ToLower(hash) ||
		size < 76 || size > maxRecordingUploadBytes || style != "" && !uploadStyle.MatchString(style) {
		return "", time.Time{}, voice.ErrInvalid
	}
	now := h.now().UTC()
	grant := UploadGrant{owner, id, hash, style, size, now, now.Add(10 * time.Minute)}
	raw, err := json.Marshal(grant)
	if err != nil {
		return "", time.Time{}, err
	}
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(h.signUpload(raw)), grant.Expires, nil
}

func (h *Handler) VerifyUpload(r *http.Request, id, digest string) (UploadGrant, error) {
	values := r.Header.Values(UploadTokenHeader)
	if len(values) != 1 || len(values[0]) > 4096 || len(h.uploadSecret) < 32 {
		return UploadGrant{}, voice.ErrInvalid
	}
	body, signature, ok := strings.Cut(values[0], ".")
	if !ok {
		return UploadGrant{}, voice.ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return UploadGrant{}, voice.ErrInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil || !hmac.Equal(h.signUpload(raw), sig) {
		return UploadGrant{}, voice.ErrInvalid
	}
	var grant UploadGrant
	if json.Unmarshal(raw, &grant) != nil || grant.ID != id || grant.Hash != digest ||
		grant.Bytes != r.ContentLength || !h.now().Before(grant.Expires) {
		return UploadGrant{}, voice.ErrInvalid
	}
	return grant, nil
}

func (h *Handler) signUpload(raw []byte) []byte {
	mac := hmac.New(sha256.New, h.uploadSecret)
	mac.Write([]byte("journal-recording-upload-v1\x00"))
	mac.Write(raw)
	return mac.Sum(nil)
}

func (h *Handler) ServeUpload(w http.ResponseWriter, r *http.Request, grant UploadGrant) {
	h.serve(w, r, grant.Owner.KeyID, grant.Hash, grant.Issued, grant.Style)
}

func (h *Handler) Cancel(owner, id string) error {
	_, err := h.executor.Store.Cancel(owner, id)
	return err
}

func (h *Handler) Withdraw(owner string) error { return h.executor.Store.Withdraw(owner) }
