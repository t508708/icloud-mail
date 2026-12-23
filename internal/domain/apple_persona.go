package domain

// ServiceRoute keeps account geography separate from the device hardware.
type ServiceRoute struct {
	Region     string `json:"region"`
	Partition  string `json:"partition"`
	Storefront string `json:"storefront,omitempty"`
	Language   string `json:"language"`
	Locale     string `json:"locale"`
	Timezone   string `json:"timezone"`
}

// DevicePersona is resolved from the saved identity and request context.
type DevicePersona struct {
	HardwareProfile DeviceHardwareProfile `json:"hardware_profile"`
	IdentityVersion int                   `json:"identity_version,omitempty"`
	DeviceID        string                `json:"device_id,omitempty"`
	SerialNumber    string                `json:"-"`
	Route           ServiceRoute          `json:"route"`
}
