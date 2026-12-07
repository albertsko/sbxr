package secrets

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestSecretReplacement(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	for _, value := range []string{"first", "second"} {
		if err := store.Set(t.Context(), "beta", []byte(value)); err != nil {
			t.Fatal(err)
		}
	}

	got, err := store.Read(t.Context(), "beta")
	if err != nil || !bytes.Equal(got, []byte("second")) {
		t.Fatalf("replacement not readable: %v", err)
	}

	if err := store.Set(t.Context(), "alpha", []byte("another")); err != nil {
		t.Fatal(err)
	}

	names, err := store.Names(t.Context())
	if err != nil || !slices.Equal(names, []string{"alpha", "beta"}) {
		t.Fatalf("names = %v, %v", names, err)
	}

	for range 2 {
		if err := store.Remove(t.Context(), "beta"); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := store.Read(t.Context(), "beta"); err == nil {
		t.Fatal("removed value still readable")
	}
}

func TestSecretValueValidation(t *testing.T) {
	t.Parallel()

	store := testStore(t)
	for _, value := range [][]byte{
		nil,
		{},
		bytes.Repeat([]byte("x"), 16385),
		[]byte("secret-marker\n"), []byte("secret-marker\r"), []byte("secret-marker\x00"),
		[]byte("secret-marker\t"), []byte("secret-marker\x7f"),
	} {
		if err := store.Set(t.Context(), "token", value); err == nil {
			t.Fatal("accepted invalid value")
		} else if strings.Contains(err.Error(), "secret-marker") {
			t.Fatal("error exposed value")
		}
	}

	value := bytes.Repeat([]byte("x"), 16384)
	if err := store.Set(t.Context(), "token", value); err != nil {
		t.Fatal(err)
	}

	got, err := store.Read(t.Context(), "token")
	if err != nil || !bytes.Equal(got, value) {
		t.Fatalf("maximum value rejected: %v", err)
	}

	for _, name := range []string{"", "Upper", "../escape", "-first", string(bytes.Repeat([]byte("a"), 64))} {
		if err := store.Set(t.Context(), name, []byte("valid")); err == nil {
			t.Fatal("accepted invalid name")
		}

		if _, err := store.Read(t.Context(), name); err == nil {
			t.Fatal("read invalid name")
		}

		if err := store.Remove(t.Context(), name); err == nil {
			t.Fatal("removed invalid name")
		}
	}
}
