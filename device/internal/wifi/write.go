package wifi

import "log"

// WriteStationConf writes a one-network emOS conf and returns.
// It does not associate, does not bounce the interface, and does not
// wait for a controller. Change still does those, and openDot must not
// call Change.
func WriteStationConf(ssid []byte, psk string) error {
	if err := validate(ssid, psk); err != nil {
		return err
	}
	log.Printf("[wifi] station conf for %s", SSIDText(ssid))
	return writeConf(composeConf(ssid, psk))
}
