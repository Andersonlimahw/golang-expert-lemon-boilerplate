package privacy

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestAES256GCMSealBindsAADAndDetectsTampering(t *testing.T) {
	key, err := NewDataKey()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(key, []byte("personal data"), []byte("subject|field"))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := Open(key, sealed, []byte("subject|field"))
	if err != nil || string(opened) != "personal data" {
		t.Fatalf("Open() = %q, %v", opened, err)
	}
	if _, err := Open(key, sealed, []byte("other-subject|field")); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("wrong AAD error = %v, want ErrIntegrity", err)
	}
	sealed[len(sealed)-1] ^= 0x01
	if _, err := Open(key, sealed, []byte("subject|field")); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("tamper error = %v, want ErrIntegrity", err)
	}
}

func TestLoadKEKsRequiresProductionKeyAndSupportsOnePreviousKey(t *testing.T) {
	if _, err := LoadKEKs(func(string) string { return "" }, true); err == nil {
		t.Fatal("production accepted a missing KEK")
	}
	activeBytes := make([]byte, keySize)
	previousBytes := make([]byte, keySize)
	activeBytes[0], previousBytes[0] = 1, 2
	values := map[string]string{
		"LGPD_KEK_BASE64":          base64.StdEncoding.EncodeToString(activeBytes),
		"LGPD_KEK_ID":              "current",
		"LGPD_PREVIOUS_KEK_BASE64": base64.StdEncoding.EncodeToString(previousBytes),
		"LGPD_PREVIOUS_KEK_ID":     "previous",
	}
	keks, err := LoadKEKs(func(name string) string { return values[name] }, true)
	if err != nil {
		t.Fatal(err)
	}
	activeID, active, err := keks.Active()
	if err != nil || activeID != "current" || string(active) != string(activeBytes) {
		t.Fatalf("active KEK = %q, valid=%t, err=%v", activeID, string(active) == string(activeBytes), err)
	}
	previous, ok := keks.Find("previous")
	if !ok || string(previous) != string(previousBytes) {
		t.Fatalf("previous KEK found=%t", ok)
	}
	if _, err := LoadKEKs(func(name string) string {
		return map[string]string{
			"LGPD_KEK_BASE64":          values["LGPD_KEK_BASE64"],
			"LGPD_KEK_ID":              "current",
			"LGPD_PREVIOUS_KEK_BASE64": values["LGPD_PREVIOUS_KEK_BASE64"],
			"LGPD_PREVIOUS_KEK_ID":     "current",
		}[name]
	}, true); err == nil {
		t.Fatal("duplicate active/previous key IDs were accepted")
	}
	formatted := fmt.Sprintf("%+v %#v %s", keks, keks, keks)
	if strings.Contains(formatted, values["LGPD_KEK_BASE64"]) || strings.Contains(formatted, values["LGPD_PREVIOUS_KEK_BASE64"]) || !strings.Contains(formatted, "redacted") {
		t.Fatal("formatted KEKs exposed key material")
	}
}

func TestProtectorEncryptsRedactsAndRevealsRegisteredFields(t *testing.T) {
	userID := uuid.New()
	keys := &memoryKeys{values: make(map[uuid.UUID][]byte), destroyed: make(map[uuid.UUID]bool)}
	protector, err := NewProtector(keys, Registration{
		EventType: "identity.user-registered", SubjectField: "userId", Fields: []string{"email", "displayName"},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"userId":"` + userID.String() + `","email":"ada@example.com","displayName":"Ada Lovelace","role":"lgpd:v1:literal"}`)
	protected, err := protector.Protect(context.Background(), nil, "identity.user-registered", raw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(protected), "ada@example.com") || strings.Contains(string(protected), "Ada Lovelace") {
		t.Fatalf("plaintext remains in protected payload: %s", protected)
	}
	opened, err := protector.Reveal(context.Background(), nil, "identity.user-registered", protected)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if err := json.Unmarshal(opened, &values); err != nil {
		t.Fatal(err)
	}
	if values["email"] != "ada@example.com" || values["displayName"] != "Ada Lovelace" || values["role"] != "lgpd:v1:literal" {
		t.Fatalf("revealed values = %v", values)
	}
	spoofed := json.RawMessage(`{"userId":"` + userID.String() + `","email":"lgpd:v1:attacker-controlled","displayName":""}`)
	protectedSpoof, err := protector.Protect(context.Background(), nil, "identity.user-registered", spoofed)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(protectedSpoof), "lgpd:v1:attacker-controlled") {
		t.Fatalf("sensitive field marker bypassed encryption: %s", protectedSpoof)
	}
	openedSpoof, err := protector.Reveal(context.Background(), nil, "identity.user-registered", protectedSpoof)
	if err != nil || !strings.Contains(string(openedSpoof), "lgpd:v1:attacker-controlled") {
		t.Fatalf("spoofed text did not round-trip as encrypted data: %s, %v", openedSpoof, err)
	}
	if err := keys.Destroy(context.Background(), nil, userID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	redacted, err := protector.Reveal(context.Background(), nil, "identity.user-registered", protected)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(redacted), "ada@example.com") || !strings.Contains(string(redacted), Redacted) {
		t.Fatalf("revealed destroyed key data = %s", redacted)
	}
}

type memoryKeys struct {
	mu        sync.Mutex
	values    map[uuid.UUID][]byte
	destroyed map[uuid.UUID]bool
}

func (m *memoryKeys) KeyForWrite(_ context.Context, _ Transaction, subject uuid.UUID) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.destroyed[subject] {
		return nil, false, nil
	}
	key := m.values[subject]
	if key == nil {
		var err error
		key, err = NewDataKey()
		if err != nil {
			return nil, false, err
		}
		m.values[subject] = key
	}
	return append([]byte(nil), key...), true, nil
}

func (m *memoryKeys) KeyForRead(_ context.Context, _ QueryRower, subject uuid.UUID) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := m.values[subject]
	if m.destroyed[subject] || key == nil {
		return nil, false, nil
	}
	return append([]byte(nil), key...), true, nil
}

func (m *memoryKeys) Destroy(_ context.Context, _ Transaction, subject uuid.UUID, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.destroyed[subject] = true
	for i := range m.values[subject] {
		m.values[subject][i] = 0
	}
	delete(m.values, subject)
	return nil
}
