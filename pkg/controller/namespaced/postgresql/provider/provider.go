package provider

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"

	"github.com/crossplane-contrib/provider-sql/apis/namespaced/postgresql/v1alpha1"
	"github.com/crossplane-contrib/provider-sql/pkg/clients"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/awsiam"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/postgresql"
	"github.com/crossplane-contrib/provider-sql/pkg/clients/xsql"
	provErrors "github.com/crossplane-contrib/provider-sql/pkg/controller/namespaced/errors"
	postgresqltls "github.com/crossplane-contrib/provider-sql/pkg/controller/postgresql/tls"
)

const defaultAzurePostgreSQLTokenScope = "https://ossrdbms-aad.database.windows.net/.default"

type ProviderInfo struct {
	PasswordProvider   xsql.PasswordProvider
	ProviderConfigName string
	SecretData         map[string][]byte
	DefaultDatabase    string
	SSLMode            *string
}

// newIAMToken prepares a token provider used for every physical connection.
// Tests replace this factory to avoid AWS access.
var newIAMToken = awsiam.NewTokenProvider

type providerConfigDetails struct {
	secretKey       client.ObjectKey
	defaultDatabase string
	sslMode         *string
	keyMapping      map[string]string
	source          v1alpha1.PostgreSQLConnectionSource
	region          *string
	caRef           *xpv2.SecretKeySelector
	configIdentity  string
	authMode        xsql.AuthenticationMode
	tokenScope      string
}

func GetProviderConfig(ctx context.Context, kube client.Client, mg resource.ModernManaged) (ProviderInfo, error) {
	details, err := getProviderConfigDetails(ctx, kube, mg)
	if err != nil {
		return ProviderInfo{}, err
	}
	if details.secretKey.Name == "" || details.secretKey.Namespace == "" {
		return ProviderInfo{}, provErrors.MissingSecretRefError()
	}

	s := &corev1.Secret{}
	if err := kube.Get(ctx, details.secretKey, s); err != nil {
		return ProviderInfo{}, provErrors.GetSecretError(err)
	}

	info := ProviderInfo{
		ProviderConfigName: mg.GetProviderConfigReference().Name,
		SecretData:         xsql.WithAuthentication(xsql.RemapCredentialKeys(s.Data, details.keyMapping), details.authMode, details.tokenScope),
		DefaultDatabase:    details.defaultDatabase,
		SSLMode:            details.sslMode,
	}
	return configureConnection(ctx, kube, info, details)
}

func configureConnection(ctx context.Context, kube client.Client, info ProviderInfo, details providerConfigDetails) (ProviderInfo, error) {
	if details.source == v1alpha1.CredentialsSourceAWSIAMAuth {
		password, err := newIAMToken(ctx, details.region, info.SecretData)
		if err != nil {
			return ProviderInfo{}, provErrors.GenerateIAMTokenError(err)
		}
		info.PasswordProvider = password
		mode := postgresql.EnsureTLS(clients.ToString(info.SSLMode))
		info.SSLMode = &mode
	}
	mode, err := postgresqltls.LoadConfig(ctx, kube, details.configIdentity, clients.ToString(info.SSLMode), string(info.SecretData[xpv2.CredentialsSecretEndpointKey]), details.caRef)
	if err != nil {
		return ProviderInfo{}, fmt.Errorf("cannot configure PostgreSQL TLS: %w", err)
	}
	if details.caRef != nil {
		info.SSLMode = &mode
	}
	return info, nil
}

func getProviderConfigDetails(ctx context.Context, kube client.Client, mg resource.ModernManaged) (providerConfigDetails, error) {
	ref := mg.GetProviderConfigReference()
	switch ref.Kind {
	case v1alpha1.ProviderConfigKind:
		return getNamespacedProviderConfigDetails(ctx, kube, ref.Name, mg.GetNamespace())
	case v1alpha1.ClusterProviderConfigKind:
		return getClusterProviderConfigDetails(ctx, kube, ref.Name)
	default:
		return providerConfigDetails{}, provErrors.InvalidProviderConfigKindError(ref.Kind)
	}
}

func getNamespacedProviderConfigDetails(ctx context.Context, kube client.Client, name, namespace string) (providerConfigDetails, error) {
	config := &v1alpha1.ProviderConfig{}
	if err := kube.Get(ctx, client.ObjectKey{Name: name, Namespace: namespace}, config); err != nil {
		return providerConfigDetails{}, provErrors.GetProviderConfigError(err)
	}
	credentials := config.Spec.Credentials
	var caRef *xpv2.SecretKeySelector
	if config.Spec.TLSConfig != nil {
		caRef = config.Spec.TLSConfig.CACert.SecretRef.ToSecretKeySelector(namespace)
	}
	return newProviderConfigDetails(
		client.ObjectKey{Name: credentials.ConnectionSecretRef.Name, Namespace: namespace},
		config.Spec.DefaultDatabase,
		config.Spec.SSLMode,
		credentials.SecretKeyMapping,
		credentials.Source,
		credentials.Region,
		caRef,
		"namespaced/ProviderConfig/"+namespace+"/"+name,
		credentials.AzureWorkloadIdentity,
	), nil
}

func getClusterProviderConfigDetails(ctx context.Context, kube client.Client, name string) (providerConfigDetails, error) {
	config := &v1alpha1.ClusterProviderConfig{}
	if err := kube.Get(ctx, client.ObjectKey{Name: name}, config); err != nil {
		return providerConfigDetails{}, provErrors.GetClusterProviderConfigError(err)
	}
	credentials := config.Spec.Credentials
	var caRef *xpv2.SecretKeySelector
	if config.Spec.TLSConfig != nil {
		caRef = &config.Spec.TLSConfig.CACert.SecretRef
	}
	return newProviderConfigDetails(
		client.ObjectKey{Name: credentials.ConnectionSecretRef.Name, Namespace: credentials.ConnectionSecretRef.Namespace},
		config.Spec.DefaultDatabase,
		config.Spec.SSLMode,
		credentials.SecretKeyMapping,
		credentials.Source,
		credentials.Region,
		caRef,
		"namespaced/ClusterProviderConfig/"+config.Name,
		credentials.AzureWorkloadIdentity,
	), nil
}

func newProviderConfigDetails(secretKey client.ObjectKey, defaultDatabase string, sslMode *string, keyMapping *v1alpha1.SecretKeyMapping, source v1alpha1.PostgreSQLConnectionSource, region *string, caRef *xpv2.SecretKeySelector, configIdentity string, azureWorkloadIdentity *v1alpha1.AzureWorkloadIdentityCredentials) providerConfigDetails {
	authMode, tokenScope := azureAuthentication(source, azureWorkloadIdentity)
	return providerConfigDetails{
		secretKey:       secretKey,
		defaultDatabase: defaultDatabase,
		sslMode:         sslMode,
		keyMapping:      keyMapping.ToMap(),
		source:          source,
		region:          region,
		caRef:           caRef,
		configIdentity:  configIdentity,
		authMode:        authMode,
		tokenScope:      tokenScope,
	}
}

func azureAuthentication(source v1alpha1.PostgreSQLConnectionSource, azureWorkloadIdentity *v1alpha1.AzureWorkloadIdentityCredentials) (xsql.AuthenticationMode, string) {
	if source != v1alpha1.CredentialsSourceAzureWorkloadIdentity {
		return xsql.AuthenticationModePassword, ""
	}
	if azureWorkloadIdentity == nil || azureWorkloadIdentity.TokenScope == "" {
		return xsql.AuthenticationModeAzureWorkloadIdentity, defaultAzurePostgreSQLTokenScope
	}
	return xsql.AuthenticationModeAzureWorkloadIdentity, azureWorkloadIdentity.TokenScope
}
