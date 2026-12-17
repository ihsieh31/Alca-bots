//go:build !darwin && (!linux || !alca_m7)

package host

func newHelperOps(_ string, _ uint32) HelperOps {
	return unsupportedHelperOps{}
}
