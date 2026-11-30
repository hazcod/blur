package durable

import (
	"reflect"
	"testing"
)

func TestTransactionDoesNotExposeRawIndexWrites(t *testing.T) {
	if _, found := reflect.TypeOf((*Tx)(nil)).MethodByName("PutIndexRecord"); found {
		t.Fatal("transaction exports an unvalidated raw index writer")
	}
}
