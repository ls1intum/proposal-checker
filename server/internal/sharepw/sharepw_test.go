package sharepw

import "testing"

// nodeHash was produced by the former Node implementation (crypto.pbkdf2, same parameters).
const nodeHash = "v1:200000:c146fb049d18d2265cb4beb580abf0d0ebbceb61087860b47b2f98a06e9d1966:c8f25c21bbdfeb7068fe5f52b06f4d64fe57c7a57bc19ee2c1e2bcf17177f919"

func TestVerifiesNodeHash(t *testing.T) {
	if !Verify("geheim-123", nodeHash) {
		t.Fatal("node hash not verified")
	}
	if Verify("wrong", nodeHash) {
		t.Fatal("wrong password accepted")
	}
}

func TestRoundTrip(t *testing.T) {
	h, err := Hash("pw")
	if err != nil {
		t.Fatal(err)
	}
	if !Verify("pw", h) || Verify("px", h) || Verify("pw", "v2:1:aa:bb") {
		t.Fatal("round trip failed")
	}
}
