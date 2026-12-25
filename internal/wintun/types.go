package wintun

// GUID is a Windows GUID (16 bytes), shared by all build targets.
type GUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}
