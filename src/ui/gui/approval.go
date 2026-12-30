//go:build gui && (linux || darwin || windows)

package gui

import (
	"sync"

	"github.com/casapps/casai/src/app"
)

type ApprovalBroker struct {
	requests chan *ApprovalRequest
	done     chan struct{}
	once     sync.Once
}

type ApprovalRequest struct {
	Change app.FileChange
	Before []byte
	answer chan bool
}

func NewApprovalBroker() *ApprovalBroker {
	return &ApprovalBroker{requests: make(chan *ApprovalRequest), done: make(chan struct{})}
}

func (broker *ApprovalBroker) Approve(change app.FileChange, before []byte) bool {
	if broker == nil {
		return false
	}
	request := &ApprovalRequest{Change: change, Before: append([]byte(nil), before...), answer: make(chan bool, 1)}
	select {
	case broker.requests <- request:
	case <-broker.done:
		return false
	}
	select {
	case approved := <-request.answer:
		return approved
	case <-broker.done:
		return false
	}
}

func (broker *ApprovalBroker) Requests() <-chan *ApprovalRequest { return broker.requests }

func (broker *ApprovalBroker) Done() <-chan struct{} { return broker.done }

func (broker *ApprovalBroker) Close() {
	if broker != nil {
		broker.once.Do(func() { close(broker.done) })
	}
}

func (request *ApprovalRequest) Resolve(approved bool) {
	if request != nil {
		select {
		case request.answer <- approved:
		default:
		}
	}
}
