package protocol

import (
	"fmt"
	"regexp"
)

var frameTypes = map[string]bool{"hello": true, "welcome": true, "sessions_sync": true, "sessions_query": true,
	"sessions_view": true, "envelope": true, "ack": true, "status": true, "error": true, "revoked": true, "ping": true, "pong": true}

var statuses = map[string]bool{StCreated: true, StSent: true, StStoredAtHub: true, StAtDevice: true, StDelivered: true, StReplied: true, StFailed: true, StExpired: true}

var msgIDRe = regexp.MustCompile(`^msg_[0-9A-Z]{26}$`)

// ValidateFrame checks a decoded frame against protocol/schema.json's rules.
func ValidateFrame(f *Frame) error {
	if !frameTypes[f.T] {
		return fmt.Errorf("unknown frame type %q", f.T)
	}
	switch f.T {
	case "envelope":
		if f.Envelope == nil {
			return fmt.Errorf("envelope frame without envelope")
		}
		if !msgIDRe.MatchString(f.Envelope.ID) {
			return fmt.Errorf("bad message id %q", f.Envelope.ID)
		}
		return f.Envelope.Validate()
	case "ack":
		if f.ID == "" {
			return fmt.Errorf("ack without id")
		}
	case "status":
		if f.ID == "" || !statuses[f.Status] {
			return fmt.Errorf("bad status frame")
		}
	case "hello":
		if f.ProtocolV == 0 || f.ClientVersion == "" {
			return fmt.Errorf("hello without protocol_v/client_version")
		}
	case "error":
		if f.Code == "" {
			return fmt.Errorf("error without code")
		}
	}
	return nil
}
