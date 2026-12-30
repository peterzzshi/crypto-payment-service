package domain

import (
	"fmt"
	"strings"
)

// NormalizeEthAddress lowercases the hex portion of an Ethereum address and
// returns it with the canonical "0x" prefix. It does not perform checksum
// validation; use ValidateEthAddress for that.
func NormalizeEthAddress(address string) (string, error) {
	if len(address) != 42 || !strings.HasPrefix(address, "0x") {
		return "", InvalidAddressError{Address: address, Reason: "must be 42 chars starting with 0x"}
	}
	for _, c := range address[2:] {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return "", InvalidAddressError{Address: address, Reason: fmt.Sprintf("invalid hex character: %c", c)}
		}
	}
	return "0x" + strings.ToLower(address[2:]), nil
}

// ValidateEthAddress checks that address is a well-formed EVM address (42 chars,
// 0x-prefixed, valid hex). Mixed-case checksum (EIP-55) is accepted but not
// enforced; callers should normalize before storage with NormalizeEthAddress.
func ValidateEthAddress(address string) error {
	_, err := NormalizeEthAddress(address)
	return err
}
