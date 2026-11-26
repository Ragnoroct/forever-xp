//go:build setupdemo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

type credentialBlob struct {
	size uint32
	data *byte
}

func pilotCredentialPath(base string) (string, error) {
	root := os.Getenv("LOCALAPPDATA")
	if root == "" {
		return "", errors.New("Windows user profile is unavailable")
	}
	key := sha256.Sum256([]byte(base))
	return filepath.Join(root, "ForeverXP", "device-"+hex.EncodeToString(key[:8])+".bin"), nil
}

func protectPilotCredential(operation string, content []byte) ([]byte, error) {
	if len(content) == 0 || len(content) > 4096 {
		return nil, errors.New("invalid saved device credential")
	}
	in := credentialBlob{uint32(len(content)), &content[0]}
	var out credentialBlob
	api := syscall.NewLazyDLL("crypt32.dll").NewProc(operation)
	result, _, err := api.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	if result == 0 {
		return nil, err
	}
	defer syscall.LocalFree(syscall.Handle(unsafe.Pointer(out.data)))
	return append([]byte(nil), unsafe.Slice(out.data, int(out.size))...), nil
}

func readPilotIdentity(base string) (pilotIdentity, error) {
	var identity pilotIdentity
	path, err := pilotCredentialPath(base)
	if err != nil {
		return identity, err
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return identity, err
	}
	content, err = protectPilotCredential("CryptUnprotectData", content)
	if err != nil {
		return identity, err
	}
	defer clear(content)
	if err := json.Unmarshal(content, &identity); err != nil {
		return pilotIdentity{}, err
	}
	if len(identity.Token) != 43 || identity.Name == "" {
		return pilotIdentity{}, errors.New("invalid saved device credential")
	}
	return identity, nil
}

func rememberPilotIdentity(base string, identity pilotIdentity) error {
	path, err := pilotCredentialPath(base)
	if err != nil {
		return err
	}
	content, err := json.Marshal(identity)
	if err != nil {
		return err
	}
	defer clear(content)
	protected, err := protectPilotCredential("CryptProtectData", content)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return replaceFile(path, protected)
}

func forgetPilotIdentity(base string) {
	if path, err := pilotCredentialPath(base); err == nil {
		_ = os.Remove(path)
	}
}
