package errlog

import "encoding/base64"

func fakeToken(enc string) string {
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		panic(err)
	}
	return string(b)
}
