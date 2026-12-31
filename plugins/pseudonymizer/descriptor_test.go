package main

import (
	"testing"

	"github.com/xolo-gateway/xolo/internal/descriptortest"
)

func TestDescriptorExplainsTheNode(t *testing.T) {
	descriptortest.CheckPlugin(t, newPlugin())
}
