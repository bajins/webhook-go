package utils

import "testing"

func TestComputeHash1(t *testing.T) {
	if got := ComputeHash1("hello", "secret"); got != "5112055c05f944f85755efc5cd8970e194e9f45b" {
		t.Fatalf("HMAC-SHA1 = %s", got)
	}
}

func TestComputeHmacSha256(t *testing.T) {
	if got := ComputeHmacSha256("hello", "secret"); got != "88aab3ede8d3adf94d26ab90d3bafd4a2083070c3bcce9c014ee04a443847c0b" {
		t.Fatalf("HMAC-SHA256 = %s", got)
	}
}
