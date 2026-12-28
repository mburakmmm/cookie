package shim

// PowerButtonOpen: arm64 machines have the button on a GPIO line, for which
// there is no driver.
func PowerButtonOpen() (bool, string) { return false, "no driver for the button of arm64 machines" }

func PowerButtonPressed() bool { return false }
