package airplay

import (
	"fmt"

	ap2 "q950a-airplay-output/internal/airplay/protocol/airplay2"
	"q950a-airplay-output/internal/airplay/protocol/raop"
)

func runTransientPairSetup(session *raop.Session, deviceID string) error {
	pairing := ap2.NewTransientPairSetup()
	m1, err := pairing.M1()
	if err != nil {
		return err
	}
	m2Resp, err := session.PairSetup(m1, deviceID, 4)
	if err != nil {
		return err
	}
	if err := requireRTSP("PAIR-SETUP M1/M2", m2Resp); err != nil {
		return err
	}
	m3, err := pairing.M3(m2Resp.Body)
	if err != nil {
		return err
	}
	m4Resp, err := session.PairSetup(m3, deviceID, 4)
	if err != nil {
		return err
	}
	if err := requireRTSP("PAIR-SETUP M3/M4", m4Resp); err != nil {
		return err
	}
	sharedSecret, err := pairing.Complete(m4Resp.Body)
	if err != nil {
		return err
	}
	cipher, err := ap2.NewControlCipher(sharedSecret)
	if err != nil {
		return err
	}
	session.SetControlCipher(cipher)
	return nil
}

func runPairVerifyPreflight(session *raop.Session) error {
	pairVerify, err := ap2.NewPairVerify("q950a-airplay-output")
	if err != nil {
		return err
	}
	m1, err := pairVerify.M1()
	if err != nil {
		return err
	}
	resp, err := session.PairVerify(m1, "", 6)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("PAIR-VERIFY preflight rejected with %d", resp.StatusCode)
	}
	return nil
}
