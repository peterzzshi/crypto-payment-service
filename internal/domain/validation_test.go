package domain

import (
	"testing"
)

func TestValidateEthAddress(t *testing.T) {
	tests := []struct {
		name    string
		address string
		wantErr bool
	}{
		{name: "valid checksummed address", address: "0xdAC17F958D2ee523a2206206994597C13D831ec7", wantErr: false},
		{name: "valid all lowercase",       address: "0xdac17f958d2ee523a2206206994597c13d831ec7", wantErr: false},
		{name: "valid all uppercase",       address: "0xDAC17F958D2EE523A2206206994597C13D831EC7", wantErr: false},
		{name: "no 0x prefix",             address: "dAC17F958D2ee523a2206206994597C13D831ec7", wantErr: true},
		{name: "too short",                address: "0xdAC17F958D2ee523a220620699",              wantErr: true},
		{name: "invalid character",        address: "0xdAC17F958D2ee523a2206206994597C13D831eG7", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEthAddress(tt.address)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateEthAddress(%q) error = %v, wantErr %v", tt.address, err, tt.wantErr)
			}
		})
	}
}

func TestNormalizeEthAddress(t *testing.T) {
	t.Run("lowercases hex", func(t *testing.T) {
		got, err := NormalizeEthAddress("0xdAC17F958D2ee523a2206206994597C13D831ec7")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "0xdac17f958d2ee523a2206206994597c13d831ec7"
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
}
