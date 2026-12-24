package docstore

import "testing"

func TestUploadShape(t *testing.T) {
	good := Upload{DocumentID: "D1", KeyVersion: "k1", Ciphertext: []byte{0}}
	if !good.Valid() {
		t.Fatal("valid upload")
	}
	for name, change := range map[string]func(*Upload){
		"number": func(u *Upload) { u.DocumentID = "../D1" }, "key": func(u *Upload) { u.KeyVersion = "" }, "body": func(u *Upload) { u.Ciphertext = nil },
	} {
		bad := good
		change(&bad)
		if bad.Valid() {
			t.Error("accepted", name)
		}
	}
}
