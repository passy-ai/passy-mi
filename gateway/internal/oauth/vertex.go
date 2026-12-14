package oauth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Vertex is not a subscription, and saying so plainly is the point of this file.
//
// There is no consent page and no seat: a Vertex customer holds a Google service account, and that
// account's JSON key mints short-lived access tokens. So the "login" here is a JSON key pasted once,
// and what the app does with it is what a service account is for: sign an assertion, trade it for a
// bearer, and renew the bearer before it expires. Nothing is invented, and no figure is claimed that
// Google did not send.

// VertexTokenURL is Google's assertion grant endpoint.
const VertexTokenURL = "https://oauth2.googleapis.com/token"

// vertexScope is the scope Vertex' generative endpoints require.
const vertexScope = "https://www.googleapis.com/auth/cloud-platform"

// VertexKey is the part of a service account JSON this package reads. The fields are Google's own
// names, so a file pasted from the console is read as it is.
type VertexKey struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
	Location    string `json:"location,omitempty"`
}

// ParseVertexKey reads a pasted service account file and refuses the shapes that cannot work.
func ParseVertexKey(raw string) (VertexKey, error) {
	var key VertexKey
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return key, errors.New("vertex: no service account key")
	}
	if err := json.Unmarshal([]byte(trimmed), &key); err != nil {
		return key, fmt.Errorf("vertex: that is not a service account key: %w", err)
	}
	switch {
	case key.ClientEmail == "":
		return key, errors.New("vertex: the key names no client_email")
	case key.PrivateKey == "":
		return key, errors.New("vertex: the key carries no private_key")
	case key.ProjectID == "":
		return key, errors.New("vertex: the key names no project_id")
	}
	if key.TokenURI == "" {
		key.TokenURI = VertexTokenURL
	}
	return key, nil
}

// VertexToken is a minted bearer and when it stops working.
type VertexToken struct {
	Access string
	Expiry time.Time
}

// MintVertexToken signs the JWT assertion and trades it for an access token.
func MintVertexToken(ctx context.Context, key VertexKey, now time.Time) (VertexToken, error) {
	if key.TokenURI == "" {
		key.TokenURI = VertexTokenURL
	}
	audience := key.TokenURI
	assertion, err := signVertexAssertion(key, audience, now)
	if err != nil {
		return VertexToken{}, err
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, key.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return VertexToken{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return VertexToken{}, fmt.Errorf("vertex: token: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return VertexToken{}, fmt.Errorf("vertex: token: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return VertexToken{}, tokenError(resp.StatusCode, body)
	}
	var decoded struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return VertexToken{}, fmt.Errorf("vertex: token: %w", err)
	}
	if decoded.AccessToken == "" {
		return VertexToken{}, errors.New("vertex: the token reply carried no access_token")
	}
	expiry := now.Add(time.Hour)
	if decoded.ExpiresIn > 0 {
		expiry = now.Add(time.Duration(decoded.ExpiresIn) * time.Second)
	}
	return VertexToken{Access: decoded.AccessToken, Expiry: expiry}, nil
}

// signVertexAssertion builds the RS256 JWT Google expects: three claims, one signature.
func signVertexAssertion(key VertexKey, audience string, now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(key.PrivateKey))
	if block == nil {
		return "", errors.New("vertex: the private key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", fmt.Errorf("vertex: the private key could not be read: %w", err)
	}
	private, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return "", errors.New("vertex: the private key is not an RSA key")
	}
	encode := base64.RawURLEncoding.EncodeToString
	header := encode([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iss":   key.ClientEmail,
		"scope": vertexScope,
		"aud":   audience,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", err
	}
	signing := header + "." + encode(claims)
	digest := sha256.Sum256([]byte(signing))
	signature, err := rsa.SignPKCS1v15(nil, private, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("vertex: the assertion could not be signed: %w", err)
	}
	return signing + "." + encode(signature), nil
}
