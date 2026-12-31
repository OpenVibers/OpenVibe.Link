package mobile

import (
	"context"
	"encoding/json"

	"github.com/OpenVibers/OpenVibe.Link/internal/pairwords"
)

// PairingWords is the computer explanation on the phone's pre-pair screen.
// The phone has no machine ID here. Do not send a code or scan result.
func PairingWords(network string) string {
	if network != pairwords.OfficialOrigin {
		return ""
	}
	n, err := pairwords.Read(context.Background(), "")
	if err != nil {
		return ""
	}
	data, _ := json.Marshal(n)
	return string(data)
}
