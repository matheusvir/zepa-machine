package machine

import (
	"context"
	"testing"
)

func TestKernelInitOperationPublishesTypedRequest(t *testing.T) {
	m := newControlMachine(t, false)
	m.RegisterKernelInitOperation()

	bufferBefore := transferBufferSnapshot(m, 4)
	const imageID = ImageID(0x12345678)
	requestID, err := m.Submit(context.Background(), ControlRequest{
		Kind:    RequestInit,
		ImageID: imageID,
	})
	if err != nil {
		t.Fatalf("Submit(RequestInit) error = %v", err)
	}

	service(m)

	for _, check := range []struct {
		name   string
		offset uint32
		want   uint32
	}{
		{"kind", RequestKindOffset, uint32(RequestInit)},
		{"image id", RequestImageIDOffset, uint32(imageID)},
		{"pid", RequestPIDOffset, 0},
		{"flags", RequestFlagsOffset, 0},
		{"valid token", RequestValidTokenOffset, 1},
		{"ack token", RequestAckTokenOffset, 0},
		{"request id", RequestIDOffset, uint32(requestID)},
		{"reserved", RequestReservedOffset, 0},
	} {
		if got := getControl(m, ControlRequestOffset+check.offset); got != check.want {
			t.Errorf("request %s = %#x, want %#x", check.name, got, check.want)
		}
	}
	if got := transferBufferSnapshot(m, 4); string(got) != string(bufferBefore) {
		t.Errorf("typed init changed the legacy transfer buffer: got %x, want %x", got, bufferBefore)
	}

	m.mu.RLock()
	if got := m.registers[ecr]; got != inputInt {
		t.Errorf("ECR = %d, want input interrupt %d", got, inputInt)
	}
	if got := m.registers[pc]; got != safePointHandlerAddr {
		t.Errorf("PC = %#x, want exception vector %#x", got, safePointHandlerAddr)
	}
	m.mu.RUnlock()

	m.control.mu.Lock()
	defer m.control.mu.Unlock()
	if m.control.active == nil || m.control.active.request.RequestID != requestID {
		t.Fatal("kernel init transaction did not remain active until ASM publishes its result")
	}
}

func TestKernelInitOperationRejectsBusyRequestSlot(t *testing.T) {
	m := newControlMachine(t, false)
	m.RegisterKernelInitOperation()
	putControl(m, ControlRequestOffset+RequestValidTokenOffset, 7)
	putControl(m, ControlRequestOffset+RequestAckTokenOffset, 6)

	const imageID = ImageID(0x12345678)
	if _, err := m.Submit(context.Background(), ControlRequest{Kind: RequestInit, ImageID: imageID}); err != nil {
		t.Fatalf("Submit(RequestInit) error = %v", err)
	}
	service(m)

	if got := getControl(m, ControlRequestOffset+RequestValidTokenOffset); got != 7 {
		t.Errorf("busy request valid token = %d, want unchanged 7", got)
	}
	if got := getControl(m, ControlRequestOffset+RequestAckTokenOffset); got != 6 {
		t.Errorf("busy request ack token = %d, want unchanged 6", got)
	}
	result, err := m.ReadResult(context.Background())
	if err != nil {
		t.Fatalf("ReadResult() error = %v", err)
	}
	if result.Kind != ResultInitFailed || result.Reason != ReasonInvalidLayout || result.ImageID != imageID {
		t.Errorf("result = %+v, want init-failed invalid-layout for image %#x", result, imageID)
	}
	event, err := m.ReadEvent(context.Background())
	if err != nil {
		t.Fatalf("ReadEvent() error = %v", err)
	}
	if event.Kind != EventInitFailed || event.Reason != ReasonInvalidLayout || event.ImageID != imageID {
		t.Errorf("event = %+v, want init-failed invalid-layout for image %#x", event, imageID)
	}
}
