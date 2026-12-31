package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type ServerKeyPair struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	PubB64  string
}

func GenerateKeyPair() (ServerKeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return ServerKeyPair{}, err
	}
	return ServerKeyPair{
		Private: priv,
		Public:  pub,
		PubB64:  base64.StdEncoding.EncodeToString(pub),
	}, nil
}

// LoadOrCreateKeyPair loads id_ed25519 / id_ed25519.pub from dataDir (0600 private key,
// atomic public key publish). If missing, generates a fresh Ed25519 pair without clobbering.
func LoadOrCreateKeyPair(dataDir string) (ServerKeyPair, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return ServerKeyPair{}, err
	}
	privPath := filepath.Join(dataDir, "id_ed25519")
	pubPath := filepath.Join(dataDir, "id_ed25519.pub")

	if rawPriv, err := os.ReadFile(privPath); err == nil {
		privBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(rawPriv)))
		if err != nil || len(privBytes) != ed25519.PrivateKeySize {
			return ServerKeyPair{}, errors.New("id_ed25519 格式无效")
		}
		priv := ed25519.PrivateKey(privBytes)
		pub := priv.Public().(ed25519.PublicKey)
		pubB64 := base64.StdEncoding.EncodeToString(pub)

		// Ensure matching public key file exists
		if existingPub, perr := os.ReadFile(pubPath); perr != nil || strings.TrimSpace(string(existingPub)) != pubB64 {
			if perr == nil && strings.TrimSpace(string(existingPub)) != pubB64 {
				return ServerKeyPair{}, errors.New("id_ed25519 与 id_ed25519.pub 不匹配")
			}
			tmp := pubPath + ".tmp"
			if err := os.WriteFile(tmp, []byte(pubB64+"\n"), 0o644); err != nil {
				return ServerKeyPair{}, err
			}
			_ = os.Rename(tmp, pubPath)
		}
		return ServerKeyPair{Private: priv, Public: pub, PubB64: pubB64}, nil
	}

	kp, err := GenerateKeyPair()
	if err != nil {
		return ServerKeyPair{}, err
	}
	// No-clobber create for private key
	f, err := os.OpenFile(privPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ServerKeyPair{}, fmt.Errorf("create id_ed25519: %w", err)
	}
	if _, err := f.WriteString(base64.StdEncoding.EncodeToString(kp.Private) + "\n"); err != nil {
		_ = f.Close()
		return ServerKeyPair{}, err
	}
	_ = f.Close()

	tmp := pubPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(kp.PubB64+"\n"), 0o644); err != nil {
		return ServerKeyPair{}, err
	}
	if err := os.Rename(tmp, pubPath); err != nil {
		return ServerKeyPair{}, err
	}
	return kp, nil
}

// ResolveServerKey resolves the -k/--key flag matching RustDesk semantics:
// "" -> no key enforcement, "_" -> load/generate from dataDir, else explicit base64 public key.
func ResolveServerKey(flagKey, dataDir string) (requireKey string, kp *ServerKeyPair, err error) {
	k := strings.TrimSpace(flagKey)
	if k == "_" {
		pair, err := LoadOrCreateKeyPair(dataDir)
		if err != nil {
			return "", nil, err
		}
		return pair.PubB64, &pair, nil
	}
	if k == "" {
		// Always load/create local pair so hbbs can sign IdPk certs if available
		pair, err := LoadOrCreateKeyPair(dataDir)
		if err != nil {
			return "", nil, err
		}
		return "", &pair, nil
	}
	if _, err := base64.StdEncoding.DecodeString(k); err != nil {
		return "", nil, errors.New("指定的公钥 Base64 格式无效")
	}
	pair, perr := LoadOrCreateKeyPair(dataDir)
	if perr == nil {
		return k, &pair, nil
	}
	return k, nil, nil
}
