// Package imageverifier implements a containerd "bindir" image verifier that requires a
// Microsoft Notary Project signature on first-party images before containerd stores them.
//
// This makes first-party image authenticity independent of transport security and of the node's
// TLS trust store: signatures are checked against Microsoft roots embedded in this binary, so only
// content Microsoft signed is accepted, whatever path the bytes took to reach the node.
//
// containerd (2.x, transfer-service pulls) invokes every executable in the bindir verifier
// directory with "-name <image> -digest <digest> -stdin-media-type <type>" before saving an
// image. Exit code 0 allows the pull; any other exit code blocks it, and stdout becomes the
// reason reported back to kubelet.
package imageverifier

import (
	"context"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/notaryproject/notation-core-go/revocation"
	revocationresult "github.com/notaryproject/notation-core-go/revocation/result"
	"github.com/notaryproject/notation-go"
	notationregistry "github.com/notaryproject/notation-go/registry"
	"github.com/notaryproject/notation-go/verifier"
	"github.com/notaryproject/notation-go/verifier/trustpolicy"
	"github.com/notaryproject/notation-go/verifier/truststore"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"oras.land/oras-go/v2/registry/remote"
	"oras.land/oras-go/v2/registry/remote/auth"
	"oras.land/oras-go/v2/registry/remote/retry"
)

// Root of the certificate chain Microsoft uses to sign MCR images (leaf: "Microsoft SCD Products
// RSA Signing"). Source: https://www.microsoft.com/pkiops/certs/Microsoft%20Supply%20Chain%20RSA%20Root%20CA%202022.crt
// SHA-256 fingerprint: 23:FF:E2:B8:BD:B9:A1:71:15:15:D4:CF:FD:A0:4B:C7:F7:93:D5:13:C7:6C:24:3F:10:20:50:7D:86:69:B7:DB
//
//go:embed roots/microsoft-supply-chain-rsa-root-ca-2022.pem
var signingRootPEM []byte

// Root of the Microsoft Time-Stamp Service chain that countersigns MCR signatures. Only used once a
// signing certificate has expired, to prove the signature was made while it was valid.
// Source: https://www.microsoft.com/pki/certs/MicRooCerAut_2010-06-23.crt
// SHA-256 fingerprint: DF:54:5B:F9:19:A2:43:9C:36:98:3B:54:CD:FC:90:3D:FA:4F:37:D3:99:6D:8D:84:B4:C3:1E:EC:6F:3C:16:3E
//
//go:embed roots/microsoft-root-certificate-authority-2010.pem
var timestampRootPEM []byte

const (
	mcrRegistry = "mcr.microsoft.com"

	signingTrustStore   = "microsoft-supply-chain"
	timestampTrustStore = "microsoft-timestamping"
	signerIdentity      = "x509.subject: C=US, ST=Washington, L=Redmond, O=Microsoft Corporation, CN=Microsoft SCD Products RSA Signing"

	// imageNameAnnotation is a signed payload annotation that records the repository the image was
	// built under (for example "k8supstream.azurecr.io/public/oss/v2/kubernetes/coredns:v1.9.4-25").
	imageNameAnnotation = "io.containerd.image.name"

	// maxSignatureAttempts bounds how many signatures a registry can make
	// us evaluate for one image.
	maxSignatureAttempts = 10

	// DefaultTimeout must stay below the containerd per_verifier_timeout AgentBaker configures (30s).
	DefaultTimeout = 25 * time.Second
)

// DefaultEnforcedRepositoryPrefixes returns the registry/repository prefixes whose images must carry
// a valid Microsoft signature. An unsigned image under an enforced prefix cannot be pulled, so only
// list namespaces that are signed. At the time of writing 344/355 oss/v2 repositories carried a
// Notary signature on their latest tag; the unsigned ones are sysext/Helm artifacts that containerd's
// CRI never pulls. Most aks/* repositories are unsigned, so they are audited rather than enforced.
func DefaultEnforcedRepositoryPrefixes() []string {
	return []string{"mcr.microsoft.com/oss/v2/"}
}

// Decision is the verifier's verdict for one pull.
type Decision struct {
	// Allow reports whether containerd may store the image.
	Allow bool
	// Enforced reports whether the image matched an enforced prefix.
	Enforced bool
	// Reason is a single line suitable for containerd's judgement reason.
	Reason string
}

// RepositoryFactory returns the Notation view of a remote repository such as
// "mcr.microsoft.com/oss/v2/kubernetes/coredns".
type RepositoryFactory func(ctx context.Context, repository string) (notationregistry.Repository, error)

// Verifier decides whether containerd may pull an image.
type Verifier struct {
	enforcedPrefixes []string
	newRepository    RepositoryFactory
	notation         notation.Verifier
}

// Option customizes a Verifier.
type Option func(*Verifier)

// WithEnforcedRepositoryPrefixes replaces DefaultEnforcedRepositoryPrefixes. Each prefix must end with "/".
func WithEnforcedRepositoryPrefixes(prefixes []string) Option {
	return func(v *Verifier) { v.enforcedPrefixes = prefixes }
}

// WithRepositoryFactory replaces the default oras-backed registry client. Used by tests.
func WithRepositoryFactory(f RepositoryFactory) Option {
	return func(v *Verifier) { v.newRepository = f }
}

// New returns a Verifier that trusts only the embedded Microsoft roots.
func New(opts ...Option) (*Verifier, error) {
	store, err := newEmbeddedTrustStore()
	if err != nil {
		return nil, err
	}
	nv, err := verifier.NewWithOptions(trustPolicy(), store, nil, verifier.VerifierOptions{
		// Revocation is not checked so that pulls never depend on reaching CRL/OCSP endpoints.
		RevocationCodeSigningValidator:  notCheckedRevocationValidator{},
		RevocationTimestampingValidator: notCheckedRevocationValidator{},
	})
	if err != nil {
		return nil, fmt.Errorf("create notation verifier: %w", err)
	}

	v := &Verifier{
		enforcedPrefixes: DefaultEnforcedRepositoryPrefixes(),
		newRepository:    newRemoteRepository,
		notation:         nv,
	}
	for _, opt := range opts {
		opt(v)
	}
	for _, p := range v.enforcedPrefixes {
		if !strings.HasSuffix(p, "/") {
			return nil, fmt.Errorf("enforced repository prefix %q must end with \"/\"", p)
		}
	}
	return v, nil
}

// Verify checks the image containerd is about to store. name is the image reference containerd is
// pulling (for example "mcr.microsoft.com/oss/v2/kubernetes/coredns:v1.9.4") and dgst is the digest
// of the root manifest or index it resolved.
func (v *Verifier) Verify(ctx context.Context, name, dgst string) Decision {
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil {
		// Unparseable names cannot be scoped, so fail closed if they look like an enforced image.
		enforced := v.isEnforced(name)
		return v.decide(enforced, false, fmt.Sprintf("cannot parse image name %q: %v", name, err))
	}
	repository := named.Name()
	enforced := v.isEnforced(repository)

	if !enforced && reference.Domain(named) != mcrRegistry {
		return Decision{Allow: true, Reason: fmt.Sprintf("%s is not a first-party MCR image; signature not required", repository)}
	}

	if _, err := digest.Parse(dgst); err != nil {
		return v.decide(enforced, false, fmt.Sprintf("invalid digest %q for %s: %v", dgst, repository, err))
	}

	if err := v.verifySignature(ctx, repository, dgst); err != nil {
		return v.decide(enforced, false, fmt.Sprintf("%s@%s: %v", repository, dgst, err))
	}
	return v.decide(enforced, true, fmt.Sprintf("%s@%s has a valid Microsoft signature", repository, dgst))
}

func (v *Verifier) verifySignature(ctx context.Context, repository, dgst string) error {
	repo, err := v.newRepository(ctx, repository)
	if err != nil {
		return fmt.Errorf("open repository: %w", err)
	}

	desc, outcomes, err := notation.Verify(ctx, v.notation, repo, notation.VerifyOptions{
		ArtifactReference:    repository + "@" + dgst,
		MaxSignatureAttempts: maxSignatureAttempts,
	})
	if err != nil {
		return fmt.Errorf("no valid Microsoft signature: %w", err)
	}
	if desc.Digest.String() != dgst {
		return fmt.Errorf("verified digest %s does not match requested digest", desc.Digest)
	}
	if len(outcomes) == 0 || outcomes[0].EnvelopeContent == nil {
		return errors.New("signature verification returned no outcome")
	}
	return checkRepositoryBinding(repository, outcomes[0].EnvelopeContent.Payload.Content)
}

// checkRepositoryBinding ensures a signature for one Microsoft-signed image is not accepted for a
// pull of a different repository. The Notary payload binds only the digest, but MCR's build pipeline records the
// source repository in a signed annotation. When present, its repository path must end with the
// requested MCR path (the build registry host and any leading "public/" segment differ).
func checkRepositoryBinding(repository string, payload []byte) error {
	var p struct {
		TargetArtifact ocispec.Descriptor `json:"targetArtifact"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return fmt.Errorf("decode signature payload: %w", err)
	}
	signedName, ok := p.TargetArtifact.Annotations[imageNameAnnotation]
	if !ok {
		return nil
	}
	signed, err := reference.ParseNormalizedNamed(signedName)
	if err != nil {
		return fmt.Errorf("decode signed image name %q: %w", signedName, err)
	}
	wantPath := strings.TrimPrefix(repository, mcrRegistry+"/")
	signedPath := reference.Path(signed)
	if signedPath != wantPath && !strings.HasSuffix(signedPath, "/"+wantPath) {
		return fmt.Errorf("signature is for repository %q, not %q", reference.Path(signed), wantPath)
	}
	return nil
}

func (v *Verifier) decide(enforced, verified bool, reason string) Decision {
	reason = strings.Join(strings.Fields(reason), " ")
	switch {
	case verified:
		return Decision{Allow: true, Enforced: enforced, Reason: reason}
	case enforced:
		return Decision{Allow: false, Enforced: true, Reason: "blocked: " + reason}
	default:
		slog.Warn("image signature verification failed in audit mode", "reason", reason)
		return Decision{Allow: true, Reason: "audit: " + reason}
	}
}

func (v *Verifier) isEnforced(repository string) bool {
	candidate := repository + "/"
	for _, p := range v.enforcedPrefixes {
		if strings.HasPrefix(candidate, p) {
			return true
		}
	}
	return false
}

func trustPolicy() *trustpolicy.Document {
	return &trustpolicy.Document{
		Version: "1.0",
		TrustPolicies: []trustpolicy.TrustPolicy{{
			Name:           "aks-first-party-mcr",
			RegistryScopes: []string{"*"},
			SignatureVerification: trustpolicy.SignatureVerification{
				VerificationLevel: trustpolicy.LevelStrict.Name,
				Override: map[trustpolicy.ValidationType]trustpolicy.ValidationAction{
					trustpolicy.TypeRevocation: trustpolicy.ActionSkip,
				},
				VerifyTimestamp: trustpolicy.OptionAfterCertExpiry,
			},
			TrustStores: []string{
				string(truststore.TypeCA) + ":" + signingTrustStore,
				string(truststore.TypeTSA) + ":" + timestampTrustStore,
			},
			TrustedIdentities: []string{signerIdentity},
		}},
	}
}

// embeddedTrustStore serves only the compiled-in Microsoft roots. It never reads the node's trust
// store.
type embeddedTrustStore map[string][]*x509.Certificate

func newEmbeddedTrustStore() (embeddedTrustStore, error) {
	signing, err := parseCertificates(signingRootPEM)
	if err != nil {
		return nil, fmt.Errorf("parse embedded signing root: %w", err)
	}
	timestamping, err := parseCertificates(timestampRootPEM)
	if err != nil {
		return nil, fmt.Errorf("parse embedded timestamping root: %w", err)
	}
	return embeddedTrustStore{
		string(truststore.TypeCA) + ":" + signingTrustStore:    signing,
		string(truststore.TypeTSA) + ":" + timestampTrustStore: timestamping,
	}, nil
}

func (s embeddedTrustStore) GetCertificates(_ context.Context, storeType truststore.Type, namedStore string) ([]*x509.Certificate, error) {
	certs, ok := s[string(storeType)+":"+namedStore]
	if !ok {
		return nil, fmt.Errorf("trust store %s:%s does not exist", storeType, namedStore)
	}
	return certs, nil
}

func parseCertificates(data []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, cert)
		data = rest
	}
	if len(certs) == 0 {
		return nil, errors.New("no certificates found")
	}
	return certs, nil
}

// notCheckedRevocationValidator reports every certificate as non-revocable so Notation does not
// call OCSP/CRL endpoints; see New for why.
type notCheckedRevocationValidator struct{}

func (notCheckedRevocationValidator) ValidateContext(_ context.Context, opts revocation.ValidateContextOptions) ([]*revocationresult.CertRevocationResult, error) {
	results := make([]*revocationresult.CertRevocationResult, len(opts.CertChain))
	for i := range results {
		results[i] = &revocationresult.CertRevocationResult{Result: revocationresult.ResultNonRevokable}
	}
	return results, nil
}

func newRemoteRepository(_ context.Context, repository string) (notationregistry.Repository, error) {
	repo, err := remote.NewRepository(repository)
	if err != nil {
		return nil, err
	}
	// MCR allows anonymous pulls. http.DefaultTransport uses the node's network configuration;
	// transport only needs to reach the registry, authenticity comes from the signature check.
	repo.Client = &auth.Client{
		Client: &http.Client{Transport: retry.NewTransport(http.DefaultTransport)},
		Cache:  auth.NewCache(),
	}
	return notationregistry.NewRepository(repo), nil
}
