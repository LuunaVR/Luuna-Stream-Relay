package preview

import (
	"errors"
	"fmt"
)

// AVCCodec is the codec string a browser asks about for an avcC record ("avc1.42C01F").
func AVCCodec(avcC []byte) (string, error) {
	if len(avcC) < 4 || avcC[0] != 1 {
		return "", errors.New("the AVC configuration is malformed")
	}
	return fmt.Sprintf("avc1.%02X%02X%02X", avcC[1], avcC[2], avcC[3]), nil
}
