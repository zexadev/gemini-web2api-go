package app

import (
	"testing"
	"time"
)

func TestCookieKeyStableAcrossTSRotationAndDeleteCleanup(t *testing.T) {
	c1 := "__Secure-1PSID=sid-abc; __Secure-1PSIDTS=ts-1; SAPISID=sapi-xyz; __Secure-1PSIDCC=cc-1"
	c2 := "__Secure-1PSID=sid-abc; __Secure-1PSIDTS=ts-2; SAPISID=sapi-xyz; __Secure-1PSIDCC=cc-2"
	if cookieKey(c1) != cookieKey(c2) {
		t.Fatalf("cookieKey changed across TS/CC rotation: %q vs %q", cookieKey(c1), cookieKey(c2))
	}
	c3 := "__Secure-1PSID=sid-other; __Secure-1PSIDTS=ts-2; SAPISID=sapi-xyz"
	if cookieKey(c1) == cookieKey(c3) {
		t.Fatalf("cookieKey collided for different __Secure-1PSID: %q", cookieKey(c1))
	}

	const testAcctID int64 = 9990021
	downgradeMu.Lock()
	downgradeUntil[downgradeKey{accountID: testAcctID, model: "pro"}] = time.Now().Add(time.Hour)
	downgradeMu.Unlock()

	clearAccountDowngrades(testAcctID)

	downgradeMu.Lock()
	_, exists := downgradeUntil[downgradeKey{accountID: testAcctID, model: "pro"}]
	downgradeMu.Unlock()
	if exists {
		t.Fatalf("expected downgrade entry for account %d to be cleared", testAcctID)
	}
}
