package provider

// Tracker capability names, as TrackerCapabilities reports them (ADR-0183).
const (
	CapabilityExecutionReader    = "execution_reader"
	CapabilityDeliveryIdentifier = "delivery_identifier"
	CapabilityBoardReader        = "board_reader"
	CapabilityTaskLinker         = "task_linker"
	CapabilityRelationReader     = "relation_reader"
	CapabilityDependencyReader   = "dependency_reader"
	CapabilityWebhookChecker     = "webhook_checker"
	CapabilityWebhookRegistrar   = "webhook_registrar"
	CapabilityReferenceNamer     = "reference_namer"
	CapabilityScopeLister        = "scope_lister"
	CapabilityScopeItemLister    = "scope_item_lister"
	CapabilityScopeProber        = "scope_prober"
	CapabilityScopeNamer         = "scope_namer"
	CapabilityScopeWebhooks      = "scope_webhook_registrar"
	CapabilityWebhookRemover     = "webhook_remover"
	CapabilityReplyReader        = "reply_reader"
	CapabilityAssignmentLister   = "assignment_lister"
)

// TrackerCapabilities names the optional tracker port interfaces t
// implements, in a fixed order. An adapter declares a capability by
// implementing its interface; this is how logs, connection reports and the
// conformance suite see the declaration.
func TrackerCapabilities(t TrackerProvider) []string {
	out := []string{}
	if _, ok := t.(ExecutionReader); ok {
		out = append(out, CapabilityExecutionReader)
	}
	if _, ok := t.(DeliveryIdentifier); ok {
		out = append(out, CapabilityDeliveryIdentifier)
	}
	if _, ok := t.(BoardReader); ok {
		out = append(out, CapabilityBoardReader)
	}
	if _, ok := t.(TaskLinker); ok {
		out = append(out, CapabilityTaskLinker)
	}
	if _, ok := t.(RelationReader); ok {
		out = append(out, CapabilityRelationReader)
	}
	if _, ok := t.(DependencyReader); ok {
		out = append(out, CapabilityDependencyReader)
	}
	if _, ok := t.(WebhookChecker); ok {
		out = append(out, CapabilityWebhookChecker)
	}
	if _, ok := t.(WebhookRegistrar); ok {
		out = append(out, CapabilityWebhookRegistrar)
	}
	if _, ok := t.(ReferenceNamer); ok {
		out = append(out, CapabilityReferenceNamer)
	}
	if _, ok := t.(ScopeLister); ok {
		out = append(out, CapabilityScopeLister)
	}
	if _, ok := t.(ScopeItemLister); ok {
		out = append(out, CapabilityScopeItemLister)
	}
	if _, ok := t.(ScopeProber); ok {
		out = append(out, CapabilityScopeProber)
	}
	if _, ok := t.(ScopeNamer); ok {
		out = append(out, CapabilityScopeNamer)
	}
	if _, ok := t.(ScopeWebhookRegistrar); ok {
		out = append(out, CapabilityScopeWebhooks)
	}
	if _, ok := t.(WebhookRemover); ok {
		out = append(out, CapabilityWebhookRemover)
	}
	if _, ok := t.(ReplyReader); ok {
		out = append(out, CapabilityReplyReader)
	}
	if _, ok := t.(AssignmentLister); ok {
		out = append(out, CapabilityAssignmentLister)
	}
	return out
}

// ReferenceNamer is implemented by a TrackerProvider whose items have a
// reference format of their own, the one its forge integrations recognise.
// A binary registers it with work.RegisterReferenceNamer so that branches
// and commit trailers use it (ADR-0183).
type ReferenceNamer interface {
	Reference(externalID string) string
}
