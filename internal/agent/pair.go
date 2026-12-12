package agent

// Pairing lets a server join without anyone copying a credential. hostd
// dials PairPath with no credential and the Upgrade token PairProtocol; appd
// answers 101, sends a short code, and keeps the connection open. A person
// enters the code in the portal, appd mints a credential bound to their
// tenant and writes it to this one connection, then closes it. The same
// transport rules as the agent channel apply, because the credential crosses
// the connection.
const (
	// PairPath is where appd serves pairing.
	PairPath = "/agent/v1/pair"
	// PairProtocol is the Upgrade token for pairing.
	PairProtocol = "asetto-pair/1"
	// HostnameHeader carries the name hostd reports for the confirm screen.
	// appd treats it as untrusted text.
	HostnameHeader = "X-Pair-Hostname"

	// MaxPairFrameBytes bounds one pairing frame.
	MaxPairFrameBytes = 4096
)

// Pairing frame types. appd sends them; hostd sends nothing after the upgrade.
const (
	PairTypeCode       = "code"       // a code to show, with its validity
	PairTypeCredential = "credential" // the claimed credential; the last frame
	PairTypeExpired    = "expired"    // the code ran out; ask again
)

// PairFrame is the one pairing message shape.
type PairFrame struct {
	Type       string `json:"type"`
	Code       string `json:"code,omitempty"`
	ExpiresIn  int    `json:"expires_in,omitempty"` // seconds
	Credential string `json:"credential,omitempty"`
}
