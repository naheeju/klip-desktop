package domain

import "time"

// Device is a phone that has been paired with this laptop.
//
// Only the hash of its secret is kept: reading the device file must not be
// enough to impersonate the phone.
type Device struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	SecretHash string    `json:"secret_hash"`
	PairedAt   time.Time `json:"paired_at"`
}

// Credentials are what a peer presents to prove who it is.
type Credentials struct {
	DeviceID string
	Secret   string // set by paired devices
	Token    string // set once, when a new device pairs
	Name     string
}
