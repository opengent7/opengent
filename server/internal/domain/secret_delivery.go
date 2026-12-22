package domain

type SecretDeliveryReadiness struct {
	UserIsolation        bool
	RuntimeIdentityReady bool
	SecretInjectionReady bool
	T3EphemeralReady     bool
}

func (r SecretDeliveryReadiness) CanDeliverInstanceSecrets() bool {
	return r.UserIsolation && r.SecretInjectionReady
}

func (r SecretDeliveryReadiness) CanDeliverDirectProviderSecrets() bool {
	return r.UserIsolation && r.SecretInjectionReady
}

func (r SecretDeliveryReadiness) CanDeliverT3SecretStoreKey() bool {
	return r.UserIsolation && r.T3EphemeralReady
}

func (r SecretDeliveryReadiness) CanDeliverDirectMCPSecrets() bool {
	return r.UserIsolation && r.SecretInjectionReady
}

func (r SecretDeliveryReadiness) CanDeliverGatewaySubstitution() bool {
	return r.RuntimeIdentityReady
}
