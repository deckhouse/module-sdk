/*
Copyright 2024 Flant JSC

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

package tlscertificate

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudflare/cfssl/config"
	"github.com/cloudflare/cfssl/csr"
	"github.com/cloudflare/cfssl/signer/local"
	certificatesv1 "k8s.io/api/certificates/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	"github.com/deckhouse/deckhouse/pkg/log"

	"github.com/deckhouse/module-sdk/pkg"
	"github.com/deckhouse/module-sdk/pkg/certificate"
	objectpatch "github.com/deckhouse/module-sdk/pkg/object-patch"
	"github.com/deckhouse/module-sdk/pkg/registry"
)

const (
	caExpiryDuration     = (24 * time.Hour) * 365 * 10 // 10 years
	caOutdatedDuration   = (24 * time.Hour) * 365 / 2  // 6 month, just enough to renew CA certificate
	certExpiryDuration   = (24 * time.Hour) * 365 * 10 // 10 years
	certOutdatedDuration = (24 * time.Hour) * 365 / 2  // 6 month, just enough to renew certificate

	InternalTLSSnapshotKey = "secret"
)

type GenSelfSignedTLSHookConf struct {
	// SANs function which returns list of domain to include into cert. Use DefaultSANs helper
	SANs SANsGenerator

	// CN - Certificate common Name
	// often it is module name
	CN string

	// Namespace - namespace for TLS secret
	Namespace string
	// TLSSecretName - TLS secret name
	// secret must be TLS secret type https://kubernetes.io/docs/concepts/configuration/secret/#tls-secrets
	// CA certificate MUST set to ca.crt key
	TLSSecretName string

	// Usages specifies valid usage contexts for keys.
	// See: https://tools.ietf.org/html/rfc5280#section-4.2.1.3
	//      https://tools.ietf.org/html/rfc5280#section-4.2.1.12
	Usages []certificatesv1.KeyUsage

	// certificate encryption algorithm
	// Can be one of: "rsa", "ecdsa", "ed25519"
	// Default: "ecdsa"
	KeyAlgorithm string

	// certificate encryption algorith key size
	// The KeySize must match the KeyAlgorithm (more info: https://github.com/cloudflare/cfssl/blob/cb0a0a3b9daf7ba477e106f2f013dd68267f0190/csr/csr.go#L108)
	// Default: 256 bit
	KeySize int

	// FullValuesPathPrefix - prefix full path to store CA certificate TLS private key and cert
	// full paths will be
	//   FullValuesPathPrefix + .ca  - CA certificate
	//   FullValuesPathPrefix + .crt - TLS private key
	//   FullValuesPathPrefix + .key - TLS certificate
	// Example: FullValuesPathPrefix =  'prometheusMetricsAdapter.internal.adapter'
	// Values to store:
	// prometheusMetricsAdapter.internal.adapter.ca
	// prometheusMetricsAdapter.internal.adapter.crt
	// prometheusMetricsAdapter.internal.adapter.key
	// Data in values store as plain text
	// In helm templates you need use `b64enc` function to encode
	FullValuesPathPrefix string

	// BeforeHookCheck runs check function before hook execution. Function should return boolean 'continue' value
	// if return value is false - hook will stop its execution
	// if return value is true - hook will continue
	BeforeHookCheck func(input *pkg.HookInput) bool

	// CommonCA - full path to store CA certificate TLS private key and cert
	// full path will be
	//   CommonCAValuesPath
	// Example: CommonCAValuesPath =  'commonCaPath'
	// Values to store:
	// commonCaPath.<CommonCACertField>  (default: commonCaPath.crt)
	// commonCaPath.<CommonCAKeyField>   (default: commonCaPath.key)
	// Data in values store as plain text
	// In helm templates you need use `b64enc` function to encode
	CommonCAValuesPath string
	// CommonCACertField - field name for the cert within CommonCAValuesPath object.
	// Defaults to "crt" if empty.
	// Example: set to "cert" if the CA is stored as commonCaPath.cert instead of commonCaPath.crt
	CommonCACertField string
	// CommonCAKeyField - field name for the key within CommonCAValuesPath object.
	// Defaults to "key" if empty.
	CommonCAKeyField string
	// Canonical name (CN) of common CA certificate.
	// If not specified (empty), then (if no CA cert already generated) using CN property of this struct
	CommonCACanonicalName string

	// CAExpiryDuration is duration of CA certificate validity
	// if not specified (zero value), then using default value
	CAExpiryDuration time.Duration
	// CAOutdatedDuration defines how long before expiration
	// a CA certificate is considered outdated and should be renewed.
	// If not specified (zero value), then the default value is used.
	CAOutdatedDuration time.Duration
	// CertExpiryDuration is duration of certificate validity
	// if not specified (zero value), then using default value
	CertExpiryDuration time.Duration
	// CertOutdatedDuration defines how long before expiration
	// a certificate is considered outdated and should be renewed.
	// If not specified (zero value), then the default value is used.
	CertOutdatedDuration time.Duration
}

func (gss GenSelfSignedTLSHookConf) Path() string {
	return strings.TrimSuffix(gss.FullValuesPathPrefix, ".")
}

func (gss GenSelfSignedTLSHookConf) CommonCAPath() string {
	return strings.TrimSuffix(gss.CommonCAValuesPath, ".")
}

func (gss GenSelfSignedTLSHookConf) CACertField() string {
	if gss.CommonCACertField == "" {
		return "crt"
	}
	return gss.CommonCACertField
}

func (gss GenSelfSignedTLSHookConf) CAKeyField() string {
	if gss.CommonCAKeyField == "" {
		return "key"
	}
	return gss.CommonCAKeyField
}

// SANsGenerator function for generating sans
type SANsGenerator func(input *pkg.HookInput) []string

var JQFilterTLS = `{
    "key": .data."tls.key",
    "crt": .data."tls.crt",
    "ca": .data."ca.crt"
}`

// RegisterInternalTLSHookEM must be used for external modules
//
// The hook copies the TLS bundle from the Secret binding snapshot into values.
// While the snapshot is empty, it reuses a valid bundle from values across hook runs.
// It issues a new bundle when the selected bundle is missing or needs renewal.
// The module's Helm chart must persist the resulting CA, certificate and key in the Secret.
func RegisterInternalTLSHookEM(conf GenSelfSignedTLSHookConf) bool {
	return registry.RegisterFunc(GenSelfSignedTLSConfig(conf), GenSelfSignedTLS(conf))
}

func GenSelfSignedTLSConfig(conf GenSelfSignedTLSHookConf) *pkg.HookConfig {
	return &pkg.HookConfig{
		OnBeforeHelm: &pkg.OrderedConfig{Order: 5},
		Kubernetes: []pkg.KubernetesConfig{
			{
				Name:       InternalTLSSnapshotKey,
				APIVersion: "v1",
				Kind:       "Secret",
				NamespaceSelector: &pkg.NamespaceSelector{
					NameSelector: &pkg.NameSelector{
						MatchNames: []string{conf.Namespace},
					},
				},
				NameSelector: &pkg.NameSelector{
					MatchNames: []string{conf.TLSSecretName},
				},
				JqFilter: JQFilterTLS,
			},
		},
		Schedule: []pkg.ScheduleConfig{
			{
				Name:    "internalTLSSchedule",
				Crontab: "42 4 * * *",
			},
		},
	}
}

type SelfSignedCertValues struct {
	CA                 *certificate.Authority
	CN                 string
	KeyAlgorithm       string
	KeySize            int
	SANs               []string
	Usages             []string
	CAExpireDuration   time.Duration
	CertExpireDuration time.Duration
}

func GenSelfSignedTLS(conf GenSelfSignedTLSHookConf) func(ctx context.Context, input *pkg.HookInput) error {
	var usages []string

	if conf.Usages == nil {
		usages = []string{
			"signing",
			"key encipherment",
			"requestheader-client",
		}
	} else {
		for _, v := range conf.Usages {
			usages = append(usages, string(v))
		}
	}

	keyAlgorithm := conf.KeyAlgorithm
	keySize := conf.KeySize

	if len(keyAlgorithm) == 0 {
		keyAlgorithm = "ecdsa"
	}

	if keySize < 128 {
		keySize = 256
	}

	// some fool-proof validation
	keyReq := csr.KeyRequest{A: keyAlgorithm, S: keySize}
	algo := keyReq.SigAlgo()
	if algo == x509.UnknownSignatureAlgorithm {
		panic(errors.New("unknown KeyAlgorithm"))
	}

	_, err := keyReq.Generate()
	if err != nil {
		panic(fmt.Errorf("bad KeySize/KeyAlgorithm combination: %w", err))
	}

	caExpiryDuration := caExpiryDuration
	if conf.CAExpiryDuration != 0 {
		caExpiryDuration = conf.CAExpiryDuration
	}
	caOutdatedDuration := caOutdatedDuration
	if conf.CAOutdatedDuration != 0 {
		caOutdatedDuration = conf.CAOutdatedDuration
	}
	certExpiryDuration := certExpiryDuration
	if conf.CertExpiryDuration != 0 {
		certExpiryDuration = conf.CertExpiryDuration
	}
	certOutdatedDuration := certOutdatedDuration
	if conf.CertOutdatedDuration != 0 {
		certOutdatedDuration = conf.CertOutdatedDuration
	}

	certConfig := SelfSignedCertValues{
		CN:                 conf.CN,
		KeyAlgorithm:       keyAlgorithm,
		KeySize:            keySize,
		Usages:             usages,
		CAExpireDuration:   caExpiryDuration,
		CertExpireDuration: certExpiryDuration,
	}

	return func(_ context.Context, input *pkg.HookInput) error {
		if conf.BeforeHookCheck != nil && !conf.BeforeHookCheck(input) {
			return nil
		}

		want := certConfig
		want.SANs = conf.SANs(input)
		current, err := currentTLSValues(input, conf.Path())
		if err != nil {
			return err
		}

		if conf.CommonCAValuesPath != "" {
			certPath := conf.CommonCAPath() + "." + conf.CACertField()
			keyPath := conf.CommonCAPath() + "." + conf.CAKeyField()
			want.CA, err = getCommonCA(input, certPath, keyPath, want.CAExpireDuration, caOutdatedDuration)
			if err != nil {
				commonCACanonicalName := conf.CommonCACanonicalName

				if len(commonCACanonicalName) == 0 {
					commonCACanonicalName = conf.CN
				}

				want.CA, err = want.generateCA(commonCACanonicalName)
				if err != nil {
					return err
				}
				input.Values.Set(certPath, string(want.CA.Cert))
				input.Values.Set(keyPath, string(want.CA.Key))
			}
		}

		if err := current.validate(want, caOutdatedDuration, certOutdatedDuration); err != nil {
			if current != (CertValues{}) {
				input.Logger.Warn("reissuing TLS certificate", log.Err(err))
			}
			cert, err := generateNewSelfSignedTLS(want)
			if err != nil {
				return fmt.Errorf("generate new self signed tls: %w", err)
			}
			current = convCertToValues(cert)
			// A shared CA can impose additional constraints on what it may sign.
			// Verify the new bundle before publishing it, without the renewal window.
			if err := current.validate(want, 0, 0); err != nil {
				return fmt.Errorf("verify newly issued TLS certificate: %w", err)
			}
		}

		input.Values.Set(conf.Path(), current)

		return nil
	}
}

type CertValues struct {
	CA  string `json:"ca"`
	Crt string `json:"crt"`
	Key string `json:"key"`
}

func currentTLSValues(input *pkg.HookInput, valuesPath string) (CertValues, error) {
	certs, err := objectpatch.UnmarshalToStruct[certificate.Certificate](input.Snapshots, InternalTLSSnapshotKey)
	if err != nil {
		return CertValues{}, fmt.Errorf("unmarshal TLS snapshot: %w", err)
	}
	if len(certs) > 0 {
		return convCertToValues(&certs[0]), nil
	}

	v := input.Values.Get(valuesPath)
	return CertValues{
		CA:  v.Get("ca").String(),
		Crt: v.Get("crt").String(),
		Key: v.Get("key").String(),
	}, nil
}

func (v CertValues) validate(want SelfSignedCertValues, caOutdated, certOutdated time.Duration) error {
	ca, keyPair, err := certificate.ParseCertificatesFromPEM([]byte(v.CA), []byte(v.Crt), []byte(v.Key))
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(keyPair.Certificate[0])
	if err != nil {
		return err
	}
	if want.CA != nil && v.CA != string(want.CA.Cert) {
		return errors.New("certificate CA differs from the common CA")
	}
	if isOutdated(ca, want.CAExpireDuration, caOutdated) || isOutdated(leaf, want.CertExpireDuration, certOutdated) {
		return errors.New("certificate or CA is outside the configured validity period")
	}
	if !hasExpectedSANs(leaf, want.SANs) {
		return errors.New("certificate SANs differ from the configured SANs")
	}
	return verifyCertificateChain(leaf, ca, want.Usages)
}

func verifyCertificateChain(leaf, ca *x509.Certificate, usages []string) error {
	if leaf.Equal(ca) {
		return errors.New("TLS certificate is its own CA")
	}
	profile := config.SigningProfile{Usage: usages}
	ku, eku, _ := profile.Usages()
	if leaf.KeyUsage != ku || len(leaf.UnknownExtKeyUsage) != 0 ||
		!sets.New(leaf.ExtKeyUsage...).Equal(sets.New(eku...)) {
		return errors.New("certificate key usages differ from the configured usages")
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if len(eku) == 0 {
		eku = []x509.ExtKeyUsage{x509.ExtKeyUsageAny}
	}
	// Verify accepts a chain that permits any requested usage. Each usage
	// advertised by this certificate must be permitted by its CA.
	for _, usage := range eku {
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
			return fmt.Errorf("verify TLS certificate chain: %w", err)
		}
	}
	return nil
}

// The certificate mapping "cert" -> "crt". We are migrating to "crt" naming for certificates
// in values.
func convCertToValues(cert *certificate.Certificate) CertValues {
	return CertValues{
		CA:  string(cert.CA),
		Crt: string(cert.Cert),
		Key: string(cert.Key),
	}
}

var ErrCertificateIsNotFound = errors.New("certificate is not found")
var ErrCAIsInvalidOrOutdated = errors.New("ca is invalid or outdated")

func getCommonCA(input *pkg.HookInput, certPath, keyPath string, caExpiryDuration, caOutdatedDuration time.Duration) (*certificate.Authority, error) {
	certVal, ok := input.Values.GetOk(certPath)
	if !ok {
		return nil, ErrCertificateIsNotFound
	}

	keyVal, ok := input.Values.GetOk(keyPath)
	if !ok {
		return nil, ErrCertificateIsNotFound
	}

	auth := &certificate.Authority{
		Cert: []byte(certVal.String()),
		Key:  []byte(keyVal.String()),
	}

	ca, err := certificate.ParseCertificate(auth.Cert)
	if err != nil {
		input.Logger.Error("is outdated ca", log.Err(err))

		return nil, err
	}

	if !ca.IsCA || (ca.KeyUsage != 0 && ca.KeyUsage&x509.KeyUsageCertSign == 0) {
		return nil, ErrCAIsInvalidOrOutdated
	}
	if isOutdated(ca, caExpiryDuration, caOutdatedDuration) {
		return nil, ErrCAIsInvalidOrOutdated
	}
	return auth, nil
}

func (p SelfSignedCertValues) generateCA(name string) (*certificate.Authority, error) {
	ca, err := certificate.GenerateCA(name,
		certificate.WithKeyAlgo(p.KeyAlgorithm),
		certificate.WithKeySize(p.KeySize),
		certificate.WithCAExpiry(p.CAExpireDuration))
	if err != nil {
		return nil, fmt.Errorf("generate ca: %w", err)
	}
	return ca, nil
}

func generateNewSelfSignedTLS(input SelfSignedCertValues) (*certificate.Certificate, error) {
	if input.CA == nil {
		var err error
		input.CA, err = input.generateCA(input.CN)
		if err != nil {
			return nil, err
		}
	}

	cert, err := certificate.GenerateSelfSignedCert(
		input.CN,
		input.CA,
		certificate.WithSANs(input.SANs...),
		certificate.WithKeyAlgo(input.KeyAlgorithm),
		certificate.WithKeySize(input.KeySize),
		certificate.WithSigningDefaultExpiry(input.CertExpireDuration),
		certificate.WithSigningDefaultUsage(input.Usages),
	)
	if err != nil {
		return nil, fmt.Errorf("generate ca: %w", err)
	}

	return cert, nil
}

func isOutdated(cert *x509.Certificate, expiry, outdated time.Duration) bool {
	// X.509 validity timestamps have whole-second precision.
	return cert.NotAfter.Sub(cert.NotBefore) != expiry.Truncate(time.Second) ||
		time.Now().Before(cert.NotBefore) || time.Until(cert.NotAfter) < outdated
}

func hasExpectedSANs(cert *x509.Certificate, desiredSANs []string) bool {
	// Use the signer's classification and canonical form for each SAN type.
	var expected x509.Certificate
	local.OverrideHosts(&expected, desiredSANs)
	return arraysAreEqual(cert.DNSNames, expected.DNSNames) &&
		arraysAreEqual(cert.EmailAddresses, expected.EmailAddresses) &&
		arraysAreEqual(sanStrings(cert.IPAddresses), sanStrings(expected.IPAddresses)) &&
		arraysAreEqual(sanStrings(cert.URIs), sanStrings(expected.URIs))
}

func sanStrings[T fmt.Stringer](sans []T) []string {
	names := make([]string, len(sans))
	for i, san := range sans {
		names[i] = san.String()
	}
	return names
}

// DefaultSANs helper to generate list of sans for certificate
// you can also use helpers:
//
//	ClusterDomainSAN(value) to generate sans with respect of cluster domain (e.g.: "app.default.svc" with "cluster.local" value will give: app.default.svc.cluster.local
//	PublicDomainSAN(value)
func DefaultSANs(sans []string) SANsGenerator {
	return func(input *pkg.HookInput) []string {
		res := make([]string, 0, len(sans))

		clusterDomain := input.Values.Get("global.discovery.clusterDomain").String()
		publicDomainTemplate := input.Values.Get("global.modules.publicDomainTemplate").String()

		for _, san := range sans {
			switch {
			case strings.HasPrefix(san, publicDomainPrefix) && publicDomainTemplate != "":
				san = getPublicDomainSAN(publicDomainTemplate, san)

			case strings.HasPrefix(san, clusterDomainPrefix) && clusterDomain != "":
				san = getClusterDomainSAN(clusterDomain, san)
			}

			res = append(res, san)
		}

		return res
	}
}
