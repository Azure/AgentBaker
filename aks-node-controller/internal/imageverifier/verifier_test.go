package imageverifier

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/notaryproject/notation-go"
	notationregistry "github.com/notaryproject/notation-go/registry"
	"github.com/notaryproject/notation-go/signer"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	corednsName  = "mcr.microsoft.com/oss/v2/kubernetes/coredns:v1.9.4"
	coseMedia    = "application/cose"
	notarySigTyp = "application/vnd.cncf.notary.signature"
)

// signedArtifact is the real MCR index for oss/v2/kubernetes/coredns:v1.9.4 and its Microsoft
// Notary signature, captured from mcr.microsoft.com.
type signedArtifact struct {
	desc      ocispec.Descriptor
	signature []byte
}

func loadCoreDNS(t *testing.T) signedArtifact {
	t.Helper()
	raw, err := os.ReadFile("testdata/coredns-v1.9.4.descriptor.json")
	require.NoError(t, err)
	var desc ocispec.Descriptor
	require.NoError(t, json.Unmarshal(raw, &desc))
	sig, err := os.ReadFile("testdata/coredns-v1.9.4.signature.cose")
	require.NoError(t, err)
	return signedArtifact{desc: desc, signature: sig}
}

// fakeRepository plays the registry: it answers Resolve with desc
// and offers the given signature envelopes as referrers.
type fakeRepository struct {
	desc       ocispec.Descriptor
	signatures [][]byte
}

func (r *fakeRepository) Resolve(_ context.Context, ref string) (ocispec.Descriptor, error) {
	if ref != r.desc.Digest.String() {
		return ocispec.Descriptor{}, errors.New("manifest unknown")
	}
	return r.desc, nil
}

func (r *fakeRepository) ListSignatures(_ context.Context, _ ocispec.Descriptor, fn func([]ocispec.Descriptor) error) error {
	var manifests []ocispec.Descriptor
	for _, sig := range r.signatures {
		manifests = append(manifests, ocispec.Descriptor{
			MediaType:    ocispec.MediaTypeImageManifest,
			ArtifactType: notarySigTyp,
			Digest:       digest.FromBytes(sig),
			Size:         int64(len(sig)),
		})
	}
	if len(manifests) == 0 {
		return nil
	}
	return fn(manifests)
}

func (r *fakeRepository) FetchSignatureBlob(_ context.Context, desc ocispec.Descriptor) ([]byte, ocispec.Descriptor, error) {
	for _, sig := range r.signatures {
		if digest.FromBytes(sig) == desc.Digest {
			return sig, ocispec.Descriptor{MediaType: coseMedia, Digest: desc.Digest, Size: desc.Size}, nil
		}
	}
	return nil, ocispec.Descriptor{}, errors.New("blob unknown")
}

func (r *fakeRepository) PushSignature(context.Context, string, []byte, ocispec.Descriptor, map[string]string) (ocispec.Descriptor, ocispec.Descriptor, error) {
	return ocispec.Descriptor{}, ocispec.Descriptor{}, errors.New("read-only")
}

func serve(repo *fakeRepository) Option {
	return WithRepositoryFactory(func(context.Context, string) (notationregistry.Repository, error) {
		return repo, nil
	})
}

func noRegistryAccess(t *testing.T) Option {
	return WithRepositoryFactory(func(context.Context, string) (notationregistry.Repository, error) {
		t.Fatal("verifier must not contact the registry for out-of-scope images")
		return nil, nil
	})
}

// untrustedSignature signs desc with a self-generated certificate chain whose leaf carries the
// exact Microsoft signer subject, to check that the subject alone is not trusted.
func untrustedSignature(t *testing.T, desc ocispec.Descriptor) []byte {
	t.Helper()
	now := time.Now()
	rootKey, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	rootTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Untrusted Test Root CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, rootTmpl, rootTmpl, &rootKey.PublicKey, rootKey)
	require.NoError(t, err)
	root, err := x509.ParseCertificate(rootDER)
	require.NoError(t, err)

	leafKey, err := rsa.GenerateKey(rand.Reader, 3072)
	require.NoError(t, err)
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject: pkix.Name{
			Country: []string{"US"}, Province: []string{"Washington"}, Locality: []string{"Redmond"},
			Organization: []string{"Microsoft Corporation"}, CommonName: "Microsoft SCD Products RSA Signing",
		},
		NotBefore:   now.Add(-time.Hour),
		NotAfter:    now.Add(24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageCodeSigning},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, root, &leafKey.PublicKey, rootKey)
	require.NoError(t, err)
	leaf, err := x509.ParseCertificate(leafDER)
	require.NoError(t, err)

	s, err := signer.NewGenericSigner(crypto.PrivateKey(leafKey), []*x509.Certificate{leaf, root})
	require.NoError(t, err)
	sig, _, err := s.Sign(context.Background(), desc, notation.SignerSignOptions{SignatureMediaType: coseMedia})
	require.NoError(t, err)
	return sig
}

func TestVerify(t *testing.T) {
	coredns := loadCoreDNS(t)
	otherDigest := ocispec.Descriptor{
		MediaType: ocispec.MediaTypeImageIndex,
		Digest:    digest.FromString("unsigned index"),
		Size:      1071,
	}

	tests := []struct {
		name         string
		image        string
		digest       string
		opt          func(t *testing.T) Option
		wantAllow    bool
		wantEnforced bool
		wantReason   string
	}{
		{
			name:   "genuine Microsoft signature is accepted",
			image:  corednsName,
			digest: coredns.desc.Digest.String(),
			opt: func(*testing.T) Option {
				return serve(&fakeRepository{desc: coredns.desc, signatures: [][]byte{coredns.signature}})
			},
			wantAllow:    true,
			wantEnforced: true,
			wantReason:   "valid Microsoft signature",
		},
		{
			name:   "signature for another digest is rejected",
			image:  corednsName,
			digest: otherDigest.Digest.String(),
			opt: func(*testing.T) Option {
				return serve(&fakeRepository{desc: otherDigest, signatures: [][]byte{coredns.signature}})
			},
			wantEnforced: true,
			wantReason:   "content descriptor mismatch",
		},
		{
			name:   "signature chained to an untrusted root is rejected even with the Microsoft subject",
			image:  corednsName,
			digest: otherDigest.Digest.String(),
			opt: func(t *testing.T) Option {
				return serve(&fakeRepository{desc: otherDigest, signatures: [][]byte{untrustedSignature(t, otherDigest)}})
			},
			wantEnforced: true,
			wantReason:   "does not contain any trusted certificate",
		},
		{
			name:   "unsigned image under an enforced prefix is blocked",
			image:  corednsName,
			digest: otherDigest.Digest.String(),
			opt: func(*testing.T) Option {
				return serve(&fakeRepository{desc: otherDigest})
			},
			wantEnforced: true,
			wantReason:   "blocked: mcr.microsoft.com/oss/v2/kubernetes/coredns@" + otherDigest.Digest.String() + ": no valid Microsoft signature: no signature is associated",
		},
		{
			name:   "another Microsoft-signed image cannot be served under a different repository",
			image:  "mcr.microsoft.com/oss/v2/kubernetes/kube-proxy:v1.35.0",
			digest: coredns.desc.Digest.String(),
			opt: func(*testing.T) Option {
				return serve(&fakeRepository{desc: coredns.desc, signatures: [][]byte{coredns.signature}})
			},
			wantEnforced: true,
			wantReason:   `signature is for repository "public/oss/v2/kubernetes/coredns", not "oss/v2/kubernetes/kube-proxy"`,
		},
		{
			name:         "malformed digest under an enforced prefix is blocked",
			image:        corednsName,
			digest:       "sha256:not-a-digest",
			opt:          noRegistryAccess,
			wantEnforced: true,
			wantReason:   "blocked: invalid digest",
		},
		{
			name:   "unsigned first-party image outside the enforced prefixes is audited",
			image:  "mcr.microsoft.com/aks/example/component:v1.0.0",
			digest: otherDigest.Digest.String(),
			opt: func(*testing.T) Option {
				return serve(&fakeRepository{desc: otherDigest})
			},
			wantAllow:  true,
			wantReason: "audit: ",
		},
		{
			name:       "non-MCR image is out of scope",
			image:      "docker.io/library/busybox:latest",
			digest:     otherDigest.Digest.String(),
			opt:        noRegistryAccess,
			wantAllow:  true,
			wantReason: "not a first-party MCR image",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := New(tt.opt(t))
			require.NoError(t, err)

			got := v.Verify(context.Background(), tt.image, tt.digest)

			assert.Equal(t, tt.wantAllow, got.Allow, got.Reason)
			assert.Equal(t, tt.wantEnforced, got.Enforced)
			assert.Contains(t, got.Reason, tt.wantReason)
			assert.NotContains(t, got.Reason, "\n")
		})
	}
}

func TestNewRejectsPrefixWithoutTrailingSlash(t *testing.T) {
	// "mcr.microsoft.com/oss/v2" would also match "mcr.microsoft.com/oss/v2-unsigned/...".
	_, err := New(WithEnforcedRepositoryPrefixes([]string{"mcr.microsoft.com/oss/v2"}))
	require.Error(t, err)
}

func TestIsEnforcedMatchesWholePathSegments(t *testing.T) {
	v, err := New(WithEnforcedRepositoryPrefixes([]string{"mcr.microsoft.com/aks/example/"}))
	require.NoError(t, err)

	assert.True(t, v.isEnforced("mcr.microsoft.com/aks/example/component"))
	assert.False(t, v.isEnforced("mcr.microsoft.com/aks/example-debug/shell"))
}

func TestCheckRepositoryBindingAllowsSignaturesWithoutAnnotation(t *testing.T) {
	payload := `{"targetArtifact":{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"sha256:` + strings.Repeat("0", 64) + `","size":1}}`
	assert.NoError(t, checkRepositoryBinding("mcr.microsoft.com/oss/v2/kubernetes/coredns", []byte(payload)))
}
