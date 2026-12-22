// Package webauthn verifies WebAuthn (passkey) registrations and
// assertions for the daemon as relying party (ADR 0062). It implements the
// profile the daemon needs and nothing more: user verification required,
// discoverable credentials, ES256/EdDSA/RS256 keys, and the "none" and
// "packed" attestation formats, with no attestation trust. Everything it
// parses comes from a browser and is untrusted.
//
// It is a foundation package: standard library only.
package webauthn

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrInvalid wraps every refused ceremony; the message says why.
var ErrInvalid = errors.New("webauthn")

// ErrCloned is a sign counter that did not increase: the authenticator may
// have been cloned.
var ErrCloned = errors.New("webauthn: sign counter did not increase; the authenticator may be cloned")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// B64 is bytes carried as unpadded base64url in JSON, as WebAuthn's JSON
// serialization does. Padding is tolerated on input.
type B64 []byte

// MarshalJSON encodes as unpadded base64url.
func (b B64) MarshalJSON() ([]byte, error) {
	return json.Marshal(base64.RawURLEncoding.EncodeToString(b))
}

// UnmarshalJSON decodes base64url, with or without padding.
func (b *B64) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}
	v, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return invalid("bad base64url")
	}
	*b = v
	return nil
}

// RP is the relying party: the RP ID passkeys are bound to and the
// origins the browser may report.
type RP struct {
	ID      string
	Name    string
	Origins []string
}

// User is the account a passkey is created for. ID is the opaque user
// handle, never the name.
type User struct {
	ID          []byte
	Name        string
	DisplayName string
}

// Timeout is the ceremony timeout given to the browser, in milliseconds.
const Timeout = 300000

// CreationOptions is PublicKeyCredentialCreationOptions in JSON form.
type CreationOptions struct {
	Challenge              B64                 `json:"challenge"`
	RP                     rpEntity            `json:"rp"`
	User                   userEntity          `json:"user"`
	PubKeyCredParams       []credParam         `json:"pubKeyCredParams"`
	Timeout                int                 `json:"timeout"`
	ExcludeCredentials     []CredentialDesc    `json:"excludeCredentials"`
	AuthenticatorSelection authenticatorSelect `json:"authenticatorSelection"`
	Attestation            string              `json:"attestation"`
}

type rpEntity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type userEntity struct {
	ID          B64    `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

type credParam struct {
	Type string `json:"type"`
	Alg  int64  `json:"alg"`
}

type authenticatorSelect struct {
	ResidentKey        string `json:"residentKey"`
	RequireResidentKey bool   `json:"requireResidentKey"`
	UserVerification   string `json:"userVerification"`
}

// CredentialDesc is PublicKeyCredentialDescriptor.
type CredentialDesc struct {
	Type       string   `json:"type"`
	ID         B64      `json:"id"`
	Transports []string `json:"transports,omitempty"`
}

// RequestOptions is PublicKeyCredentialRequestOptions in JSON form.
type RequestOptions struct {
	Challenge        B64              `json:"challenge"`
	Timeout          int              `json:"timeout"`
	RPID             string           `json:"rpId"`
	AllowCredentials []CredentialDesc `json:"allowCredentials"`
	UserVerification string           `json:"userVerification"`
}

// CreationOptions returns the options for registering a passkey for u.
func (rp RP) CreationOptions(u User, challenge []byte, exclude []CredentialDesc) CreationOptions {
	params := make([]credParam, 0, len(Algorithms))
	for _, a := range Algorithms {
		params = append(params, credParam{Type: "public-key", Alg: a})
	}
	if exclude == nil {
		exclude = []CredentialDesc{}
	}
	return CreationOptions{
		Challenge: challenge, RP: rpEntity{ID: rp.ID, Name: rp.Name},
		User:             userEntity{ID: u.ID, Name: u.Name, DisplayName: u.DisplayName},
		PubKeyCredParams: params, Timeout: Timeout, ExcludeCredentials: exclude,
		AuthenticatorSelection: authenticatorSelect{ResidentKey: "required", RequireResidentKey: true, UserVerification: "required"},
		Attestation:            "none",
	}
}

// RequestOptions returns the options for signing in with any discoverable
// passkey of this RP.
func (rp RP) RequestOptions(challenge []byte) RequestOptions {
	return RequestOptions{Challenge: challenge, Timeout: Timeout, RPID: rp.ID, AllowCredentials: []CredentialDesc{}, UserVerification: "required"}
}

// RegistrationResponse is a PublicKeyCredential from create(), in JSON form.
type RegistrationResponse struct {
	ID       string `json:"id"`
	RawID    B64    `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    B64      `json:"clientDataJSON"`
		AttestationObject B64      `json:"attestationObject"`
		Transports        []string `json:"transports"`
	} `json:"response"`
}

// AssertionResponse is a PublicKeyCredential from get(), in JSON form.
type AssertionResponse struct {
	ID       string `json:"id"`
	RawID    B64    `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    B64 `json:"clientDataJSON"`
		AuthenticatorData B64 `json:"authenticatorData"`
		Signature         B64 `json:"signature"`
		UserHandle        B64 `json:"userHandle"`
	} `json:"response"`
}

// Credential is a registered passkey: what the daemon stores.
type Credential struct {
	ID             []byte
	PublicKey      []byte // COSE_Key
	Alg            int64
	SignCount      uint32
	AAGUID         []byte
	BackupEligible bool
	BackupState    bool
	Transports     []string
}

// Assertion is a verified sign-in.
type Assertion struct {
	SignCount   uint32
	BackupState bool
}

func checkCredentialID(id string, raw []byte, typ string) error {
	if typ != "public-key" {
		return invalid("credential type %q is not public-key", typ)
	}
	if len(raw) == 0 || len(raw) > MaxCredentialIDLen {
		return invalid("bad credential ID length %d", len(raw))
	}
	if id != base64.RawURLEncoding.EncodeToString(raw) {
		return invalid("id and rawId differ")
	}
	return nil
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

// checkClientData parses clientDataJSON and checks its type, challenge and
// origin.
func (rp RP) checkClientData(raw []byte, typ string, challenge []byte) error {
	var c clientData
	if err := json.Unmarshal(raw, &c); err != nil {
		return invalid("clientDataJSON: %v", err)
	}
	if c.Type != typ {
		return invalid("client data type %q, want %q", c.Type, typ)
	}
	got, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(c.Challenge, "="))
	if err != nil || len(challenge) == 0 || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return invalid("challenge does not match")
	}
	if !slices.Contains(rp.Origins, c.Origin) {
		return invalid("origin %q is not accepted", c.Origin)
	}
	if c.CrossOrigin {
		return invalid("cross-origin ceremonies are refused")
	}
	return nil
}

// checkAuthData checks the RP ID hash and the flags every ceremony needs.
func (rp RP) checkAuthData(a *AuthData) error {
	want := sha256.Sum256([]byte(rp.ID))
	if subtle.ConstantTimeCompare(a.RPIDHash[:], want[:]) != 1 {
		return invalid("RP ID hash does not match %q", rp.ID)
	}
	if !a.Has(FlagUP) {
		return invalid("user presence flag not set")
	}
	if !a.Has(FlagUV) {
		return invalid("user verification flag not set; user verification is required")
	}
	if a.Has(FlagBS) && !a.Has(FlagBE) {
		return invalid("backup state set without backup eligibility")
	}
	return nil
}

// VerifyRegistration verifies a create() response against the challenge
// the daemon issued, and returns the credential to store.
func (rp RP) VerifyRegistration(challenge []byte, r *RegistrationResponse) (*Credential, error) {
	if err := checkCredentialID(r.ID, r.RawID, r.Type); err != nil {
		return nil, err
	}
	if err := rp.checkClientData(r.Response.ClientDataJSON, "webauthn.create", challenge); err != nil {
		return nil, err
	}
	v, err := Decode(r.Response.AttestationObject)
	if err != nil {
		return nil, invalid("attestation object: %v", err)
	}
	obj, ok := v.(map[any]any)
	if !ok {
		return nil, invalid("attestation object is not a map")
	}
	format, _ := obj["fmt"].(string)
	stmt, okStmt := obj["attStmt"].(map[any]any)
	rawAuth, okAuth := obj["authData"].([]byte)
	if !okStmt || !okAuth {
		return nil, invalid("attestation object needs fmt, attStmt and authData")
	}
	a, err := ParseAuthData(rawAuth)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if err := rp.checkAuthData(a); err != nil {
		return nil, err
	}
	if !a.Has(FlagAT) {
		return nil, invalid("no attested credential data")
	}
	if !bytes.Equal(a.CredentialID, r.RawID) {
		return nil, invalid("credential ID differs from rawId")
	}
	key, err := ParsePublicKey(a.PublicKey)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if err := verifyAttestation(format, stmt, key, rawAuth, r.Response.ClientDataJSON); err != nil {
		return nil, err
	}
	return &Credential{
		ID: a.CredentialID, PublicKey: a.PublicKey, Alg: key.Alg, SignCount: a.SignCount, AAGUID: a.AAGUID,
		BackupEligible: a.Has(FlagBE), BackupState: a.Has(FlagBS), Transports: cleanTransports(r.Response.Transports),
	}, nil
}

// verifyAttestation checks the statement of an accepted format. Trust in
// the authenticator's maker is not checked: attestation is "none".
func verifyAttestation(format string, stmt map[any]any, key *PublicKey, authData, clientDataJSON []byte) error {
	switch format {
	case "none":
		if len(stmt) != 0 {
			return invalid("none attestation must have an empty statement")
		}
		return nil
	case "packed":
		alg, okAlg := stmt["alg"].(int64)
		sig, okSig := stmt["sig"].([]byte)
		if !okAlg || !okSig {
			return invalid("packed attestation needs alg and sig")
		}
		sum := sha256.Sum256(clientDataJSON)
		msg := append(append([]byte(nil), authData...), sum[:]...)
		x5c, hasX5C := stmt["x5c"]
		if !hasX5C {
			if alg != key.Alg {
				return invalid("self attestation algorithm %d differs from the key's %d", alg, key.Alg)
			}
			if err := key.Verify(msg, sig); err != nil {
				return invalid("packed self attestation: %v", err)
			}
			return nil
		}
		chain, ok := x5c.([]any)
		if !ok || len(chain) == 0 {
			return invalid("packed x5c must be a non-empty array")
		}
		der, ok := chain[0].([]byte)
		if !ok {
			return invalid("packed x5c entries must be bytes")
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return invalid("packed attestation certificate: %v", err)
		}
		if err := verifyWith(alg, cert.PublicKey, msg, sig); err != nil {
			return invalid("packed attestation: %v", err)
		}
		return nil
	}
	return invalid("attestation format %q is not accepted", format)
}

var knownTransports = []string{"ble", "hybrid", "internal", "nfc", "smart-card", "usb"}

func cleanTransports(in []string) []string {
	var out []string
	for _, t := range in {
		if slices.Contains(knownTransports, t) && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// VerifyAssertion verifies a get() response for cred, the stored passkey
// whose ID the response names, against the challenge the daemon issued.
// handle is the account's user handle. It returns the new sign counter to
// store; a counter that did not increase is ErrCloned.
func (rp RP) VerifyAssertion(challenge []byte, cred *Credential, handle []byte, r *AssertionResponse) (*Assertion, error) {
	if err := checkCredentialID(r.ID, r.RawID, r.Type); err != nil {
		return nil, err
	}
	if !bytes.Equal(r.RawID, cred.ID) {
		return nil, invalid("credential ID differs from the stored passkey")
	}
	if len(r.Response.UserHandle) > 0 && subtle.ConstantTimeCompare(r.Response.UserHandle, handle) != 1 {
		return nil, invalid("user handle does not match the passkey's account")
	}
	if err := rp.checkClientData(r.Response.ClientDataJSON, "webauthn.get", challenge); err != nil {
		return nil, err
	}
	a, err := ParseAuthData(r.Response.AuthenticatorData)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if err := rp.checkAuthData(a); err != nil {
		return nil, err
	}
	if a.Has(FlagAT) {
		return nil, invalid("assertion must not carry attested credential data")
	}
	key, err := ParsePublicKey(cred.PublicKey)
	if err != nil {
		return nil, invalid("stored key: %v", err)
	}
	sum := sha256.Sum256(r.Response.ClientDataJSON)
	msg := append(append([]byte(nil), r.Response.AuthenticatorData...), sum[:]...)
	if err := key.Verify(msg, r.Response.Signature); err != nil {
		return nil, invalid("%v", err)
	}
	if (a.SignCount != 0 || cred.SignCount != 0) && a.SignCount <= cred.SignCount {
		return nil, ErrCloned
	}
	return &Assertion{SignCount: a.SignCount, BackupState: a.Has(FlagBS)}, nil
}
