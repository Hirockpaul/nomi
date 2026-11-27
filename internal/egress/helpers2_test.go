package egress

import "encoding/pem"

func mustPEM(b []byte) []byte { blk, _ := pem.Decode(b); return blk.Bytes }
