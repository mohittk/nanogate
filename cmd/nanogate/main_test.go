package main

import "testing"

func TestIsLoopbackAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:8080", "localhost:8080", "[::1]:8080"} {
		if !isLoopbackAddress(address) {
			t.Errorf("%q should be loopback", address)
		}
	}
	for _, address := range []string{":8080", "0.0.0.0:8080", "192.0.2.1:8080"} {
		if isLoopbackAddress(address) {
			t.Errorf("%q should not be loopback", address)
		}
	}
}
