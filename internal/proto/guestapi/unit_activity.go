package guestapi

const MethodUnitActivity = "Activity.Units"

// UnitActivity counts busy units. It does not establish whole-guest idleness.
type UnitActivity struct {
	Count     uint32 `json:"count"`
	Transient uint32 `json:"transient"`
	Changed   uint32 `json:"changed"`
	Pending   uint32 `json:"pending"`
}
