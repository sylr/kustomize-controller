/*
Copyright 2026 The Flux authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"filippo.io/age"
	"filippo.io/age/agessh"
	"github.com/fluxcd/pkg/kustomize"
	. "github.com/onsi/gomega"
	flag "github.com/spf13/pflag"
	"golang.org/x/crypto/ssh"
	"sigs.k8s.io/kustomize/api/kv"
)

func TestAgeIdentityFlag(t *testing.T) {
	g := NewWithT(t)
	t.Cleanup(func() { kv.AgeIdentityFiles = []string{} })

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	bindAgeIdentityFlag(fs)
	g.Expect(fs.Parse([]string{
		"--age-identity=/var/lib/ssh-keys/id_age_pq",
		"--age-identity=/var/lib/ssh-keys/id_age,other",
	})).To(Succeed())

	g.Expect(kv.AgeIdentityFiles).To(Equal([]string{
		"/var/lib/ssh-keys/id_age_pq",
		"/var/lib/ssh-keys/id_age,other",
	}))
}

// TestSecureBuildAgeIdentity builds a secretGenerator holding one file
// encrypted to a hybrid post-quantum identity given with --age-identity,
// stored outside the source root, and one encrypted to an ssh-ed25519 key
// found in $HOME/.ssh. It goes through SecureBuild, as the reconciler does.
func TestSecureBuildAgeIdentity(t *testing.T) {
	g := NewWithT(t)
	t.Cleanup(func() { kv.AgeIdentityFiles = []string{} })

	home := t.TempDir()
	t.Setenv("HOME", home)
	sshRecipient := writeSSHIdentity(t, filepath.Join(home, ".ssh", "id_ed25519"))

	identityPath := filepath.Join(t.TempDir(), "id_age_pq")
	pq := writeHybridIdentity(t, identityPath)

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "kustomization.yaml"), []byte(`apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
generatorOptions:
  disableNameSuffixHash: true
secretGenerator:
- name: secrets
  files:
  - pq.txt.age
  - ssh.txt.age
`))
	writeFile(t, filepath.Join(root, "pq.txt.age"), encrypt(t, "post-quantum", pq.Recipient()))
	writeFile(t, filepath.Join(root, "ssh.txt.age"), encrypt(t, "ssh-ed25519", sshRecipient))

	// Without the flag the SSH key alone cannot decrypt the PQ file.
	_, err := kustomize.SecureBuild(root, root, false)
	g.Expect(err).To(HaveOccurred())

	kv.AgeIdentityFiles = []string{identityPath}
	g.Expect(buildSecretData(t, root)).To(Equal(map[string]string{
		"pq.txt":  "post-quantum",
		"ssh.txt": "ssh-ed25519",
	}))

	// A rotated identity file is read again on the next build.
	rotated := writeHybridIdentity(t, identityPath)
	writeFile(t, filepath.Join(root, "pq.txt.age"), encrypt(t, "rotated", rotated.Recipient()))
	g.Expect(buildSecretData(t, root)).To(HaveKeyWithValue("pq.txt", "rotated"))
}

func buildSecretData(t *testing.T, root string) map[string]string {
	t.Helper()
	g := NewWithT(t)

	m, err := kustomize.SecureBuild(root, root, false)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(m.Resources()).To(HaveLen(1))

	data := map[string]string{}
	for k, v := range m.Resources()[0].GetDataMap() {
		b, err := base64.StdEncoding.DecodeString(v)
		g.Expect(err).ToNot(HaveOccurred())
		data[k] = string(b)
	}
	return data
}

func writeHybridIdentity(t *testing.T, path string) *age.HybridIdentity {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, []byte("# hybrid ML-KEM-768 + X25519\n"+id.String()+"\n"))
	return id
}

func writeSSHIdentity(t *testing.T, path string) age.Recipient {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, pem.EncodeToMemory(block))
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	r, err := agessh.NewEd25519Recipient(sshPub)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func encrypt(t *testing.T, plaintext string, r age.Recipient) []byte {
	t.Helper()
	buf := new(bytes.Buffer)
	w, err := age.Encrypt(buf, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(plaintext)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}
