/*
Copyright 2026 Flant JSC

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

package tlscertificate_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	certificatesv1 "k8s.io/api/certificates/v1"

	tlscertificate "github.com/deckhouse/module-sdk/common-hooks/tls-certificate"
	"github.com/deckhouse/module-sdk/pkg/certificate"
	"github.com/deckhouse/module-sdk/testing/helpers"
)

func TestGenSelfSignedTLS_ReusesValuesBeforeSecretExists(t *testing.T) {
	conf := defaultConf()
	hook := tlscertificate.GenSelfSignedTLS(conf)
	builder := helpers.NewInputBuilder(t)
	first := builder.WithValuesJSON(discoveryValues).Build()
	require.NoError(t, hook(t.Context(), first))
	issued := extractCertValues(t, first.Values, conf.Path())
	assertCertHasExpectedSANs(t, issued)

	var values map[string]any
	require.NoError(t, json.Unmarshal([]byte(discoveryValues), &values))
	values["d8-example-module"] = map[string]any{"internal": map[string]any{"webhookCert": issued}}
	second := builder.WithValuesMap(values).Build()
	require.NoError(t, hook(t.Context(), second))
	got := extractCertValues(t, second.Values, conf.Path())
	assert.True(t, issued.CA == got.CA, "CA changed before the Secret existed")
	assert.True(t, issued.Crt == got.Crt, "certificate changed before the Secret existed")
	assert.True(t, issued.Key == got.Key, "private key changed before the Secret existed")
}

func TestGenSelfSignedTLS_ReconcilesCertificate(t *testing.T) {
	conf := defaultConf()
	conf.FullValuesPathPrefix = "webhookCert"
	hook := tlscertificate.GenSelfSignedTLS(conf)

	var saved, current certificate.Certificate
	require.NoError(t, generateCertSnapshot(t, tenYears, tenYears).UnmarshalTo(&saved))
	require.NoError(t, generateCertSnapshot(t, tenYears, tenYears).UnmarshalTo(&current))
	wrongCA := saved
	wrongCA.CA = current.CA
	wrongKey := saved
	wrongKey.Key = current.Key

	for _, tc := range []struct {
		name     string
		snapshot *certificate.Certificate
		values   certificate.Certificate
		want     *certificate.Certificate // nil when the hook must issue a valid replacement
	}{
		{"matching snapshot and values", &saved, saved, &saved},
		{"snapshot takes precedence over different valid values", &saved, current, &saved},
		{"foreign CA in values before Secret exists", nil, wrongCA, nil},
		{"mismatched key in values before Secret exists", nil, wrongKey, nil},
		{"foreign CA in snapshot", &wrongCA, wrongCA, nil},
		{"mismatched key in snapshot", &wrongKey, wrongKey, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var values map[string]any
			require.NoError(t, json.Unmarshal([]byte(discoveryValues), &values))
			values[conf.Path()] = certValues(tc.values)
			builder := helpers.NewInputBuilder(t).WithValuesMap(values)
			if tc.snapshot != nil {
				builder.WithSnapshot(tlscertificate.InternalTLSSnapshotKey, helpers.SnapshotFromObject(tc.snapshot))
			}
			in := builder.Build()
			require.NoError(t, hook(t.Context(), in))
			got := extractCertValues(t, in.Values, conf.Path())
			if tc.want != nil {
				require.True(t, got == certValues(*tc.want), "unexpected certificate bundle")
			}

			_, err := tls.X509KeyPair([]byte(got.Crt), []byte(got.Key))
			require.NoError(t, err)
			requireTrustedBundle(t, got)
		})
	}
}

// runWithPendingCert simulates a retry before Helm creates the Secret.
func runWithPendingCert(t *testing.T, conf tlscertificate.GenSelfSignedTLSHookConf, pending tlscertificate.CertValues) tlscertificate.CertValues {
	t.Helper()
	conf.FullValuesPathPrefix = "pending"
	values := runWithTLSValues(t, conf, map[string]any{conf.Path(): pending})
	return extractCertValues(t, values, conf.Path())
}

func TestGenSelfSignedTLS_TypedSANs(t *testing.T) {
	conf := defaultConf()
	hosts := []string{"example.test", "2001:0db8::1", "127.0.0.1", "service@example.test", "spiffe://example.test/service"}
	conf.SANs = tlscertificate.DefaultSANs(hosts)
	issued := runWithPendingCert(t, conf, tlscertificate.CertValues{})
	conf.SANs = tlscertificate.DefaultSANs([]string{hosts[4], hosts[3], hosts[2], "2001:db8::1", hosts[0]})
	reused := runWithPendingCert(t, conf, issued)
	require.True(t, reused == issued, "retry changed certificate with matching SANs")

	conf.SANs = tlscertificate.DefaultSANs([]string{hosts[0]})
	renewed := runWithPendingCert(t, conf, reused)
	leaf, err := certificate.ParseCertificate([]byte(renewed.Crt))
	require.NoError(t, err)
	require.Equal(t, []string{hosts[0]}, leaf.DNSNames)
	require.Empty(t, leaf.IPAddresses)
	require.Empty(t, leaf.EmailAddresses)
	require.Empty(t, leaf.URIs)
}

func TestGenSelfSignedTLS_ConfiguredUsages(t *testing.T) {
	conf := defaultConf()
	conf.Usages = []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageClientAuth}
	clientCert := runWithPendingCert(t, conf, tlscertificate.CertValues{})
	require.True(t, runWithPendingCert(t, conf, clientCert) == clientCert, "client-only certificate was reissued")

	conf.Usages = []certificatesv1.KeyUsage{certificatesv1.UsageDigitalSignature, certificatesv1.UsageServerAuth}
	serverCert := runWithPendingCert(t, conf, clientCert)
	leaf, err := certificate.ParseCertificate([]byte(serverCert.Crt))
	require.NoError(t, err)
	require.Equal(t, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, leaf.ExtKeyUsage)

	conf.Usages = append(conf.Usages, certificatesv1.UsageKeyEncipherment)
	serverCert = runWithPendingCert(t, conf, serverCert)
	leaf, err = certificate.ParseCertificate([]byte(serverCert.Crt))
	require.NoError(t, err)
	require.Equal(t, x509.KeyUsageDigitalSignature|x509.KeyUsageKeyEncipherment, leaf.KeyUsage)

	conf.Usages = append(conf.Usages, certificatesv1.UsageClientAuth)
	both := runWithPendingCert(t, conf, serverCert)
	leaf, err = certificate.ParseCertificate([]byte(both.Crt))
	require.NoError(t, err)
	require.ElementsMatch(t, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}, leaf.ExtKeyUsage)
	conf.Usages = []certificatesv1.KeyUsage{certificatesv1.UsageClientAuth, certificatesv1.UsageServerAuth, certificatesv1.UsageKeyEncipherment, certificatesv1.UsageDigitalSignature}
	require.True(t, runWithPendingCert(t, conf, both) == both, "reordering usages changed certificate")
}

func certValues(cert certificate.Certificate) tlscertificate.CertValues {
	return tlscertificate.CertValues{CA: string(cert.CA), Crt: string(cert.Cert), Key: string(cert.Key)}
}
