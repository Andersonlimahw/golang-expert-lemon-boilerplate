package privacy

// PlatformRegistrations lists user-derived text that must be protected in
// immutable event payloads. Event names are stable public contracts.
func PlatformRegistrations() []Registration {
	return []Registration{
		{EventType: "identity.user-registered", SubjectField: "userId", Fields: []string{"email", "displayName"}},
		{EventType: "payments.payment-initiated", SubjectField: "userId", Fields: []string{"description"}},
		{EventType: "payments.payment-held-for-review", SubjectField: "userId", Fields: []string{"description"}},
		{EventType: "payments.payment-released-from-review", SubjectField: "userId", Fields: []string{"description"}},
		{EventType: "payments.payment-cancelled", SubjectField: "userId", Fields: []string{"reason"}},
		{EventType: "payments.payment-rejected-in-review", SubjectField: "userId", Fields: []string{"reason"}},
		{EventType: "notifications.notification-recorded", SubjectField: "userId", Fields: []string{"message"}},
		{EventType: "snapshot:Payment", SubjectField: "userId", Fields: []string{"description", "screeningReason", "heldReason"}},
	}
}
