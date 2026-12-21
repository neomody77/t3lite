package main

import (
	"errors"
	"os"

	"t3lite.local/server/internal/auth"
)

type pairingService interface {
	CreatePairing(auth.PairingInput) (*auth.PairingCredential, error)
	RevokePairing(string) (bool, error)
}

func writeTailcatPairing(path string, service pairingService, input auth.PairingInput, environmentID string, buildLink func(string, string) (string, error)) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("cannot create Tailcat pairing file; choose a new path in a private directory")
	}
	pairing, err := service.CreatePairing(input)
	if err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return errors.New("could not create Tailcat pairing")
	}
	link, err := buildLink(environmentID, pairing.Credential)
	if err == nil {
		_, err = file.WriteString(link + "\n")
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		if _, revokeErr := service.RevokePairing(pairing.ID); revokeErr != nil {
			return errors.New("could not write Tailcat pairing file or revoke the new pairing")
		}
		return errors.New("could not write Tailcat pairing file")
	}
	return nil
}
