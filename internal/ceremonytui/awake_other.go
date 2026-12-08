//go:build !darwin

package ceremonytui

func keepAwake() func() { return func() {} }
