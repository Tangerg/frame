package browser

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	framehost "github.com/Tangerg/frame/runtime/host"
	"github.com/Tangerg/frame/sdk/go"
)

const (
	credentialSeparator    = "."
	realmCredentialPurpose = "realm:"
	useApprovalPurpose     = "use:"
)

// A sealed Realm can authenticate proof retries after its live session is reclaimed.
// The key belongs to this Bridge incarnation; reconstruction requires ResumeRealm.
type realmSigner [sha256.Size]byte

func newRealmSigner() (key realmSigner) { rand.Read(key[:]); return key }

func (key *realmSigner) token(realm framehost.RealmID) string {
	claim := base64.RawURLEncoding.EncodeToString([]byte(realm))
	return claim + credentialSeparator + key.signature(realmCredentialPurpose+claim)
}

func (key *realmSigner) approval(id string) string { return key.signature(useApprovalPurpose + id) }

func (key *realmSigner) signature(scope string) string {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (key *realmSigner) authenticate(token string) (framehost.RealmID, bool) {
	claimBytes := base64.RawURLEncoding.EncodedLen(frame.MaxNameBytes)
	signatureBytes := base64.RawURLEncoding.EncodedLen(sha256.Size)
	if len(token) > claimBytes+len(credentialSeparator)+signatureBytes {
		return "", false
	}
	claim, signature, signed := strings.Cut(token, credentialSeparator)
	if !signed || len(claim) > claimBytes || len(signature) != signatureBytes ||
		!hmac.Equal([]byte(signature), []byte(key.signature(realmCredentialPurpose+claim))) {
		return "", false
	}
	identity, err := base64.RawURLEncoding.Strict().DecodeString(claim)
	if err != nil {
		return "", false
	}
	realm := framehost.RealmID(identity)
	return realm, realm.Validate() == nil
}
