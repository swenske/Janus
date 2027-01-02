package security

import (
	"context"
	"errors"
	"io"

	janusv1beta1 "github.com/swenske/Janus/gen/janus/v1beta1"
)

// PutList gives a node a pushed list: janusctl's side and the
// Controller's of SecurityListPut. from is the address the list was
// fetched from, "" when it isn't said.
func PutList(ctx context.Context, c janusv1beta1.SecurityServiceClient, name, from string, content io.Reader) (*janusv1beta1.SecurityListPutResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel() // a list cut short is given up, never taken for whole
	stream, err := c.SecurityListPut(ctx)
	if err != nil {
		return nil, err
	}
	req := &janusv1beta1.SecurityListPutRequest{Name: name, Url: from}
	buf := make([]byte, 256<<10)
	for {
		n, rerr := content.Read(buf)
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, rerr
		}
		if n > 0 || req.Name != "" {
			req.Data = buf[:n]
			// A failed Send says io.EOF: the node's own words come with
			// CloseAndRecv.
			if stream.Send(req) != nil {
				break
			}
			req = &janusv1beta1.SecurityListPutRequest{}
		}
		if rerr != nil {
			break
		}
	}
	return stream.CloseAndRecv()
}

// PutListFailure tells a node why a pushed list couldn't be fetched.
func PutListFailure(ctx context.Context, c janusv1beta1.SecurityServiceClient, name, from, why string) error {
	stream, err := c.SecurityListPut(ctx)
	if err != nil {
		return err
	}
	_ = stream.Send(&janusv1beta1.SecurityListPutRequest{Name: name, Url: from, Error: why})
	_, err = stream.CloseAndRecv()
	return err
}
