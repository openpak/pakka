// SPDX-License-Identifier: AGPL-3.0-only
package tickets

import (
	"context"
	"net/http"
)

// LobbyBoard uses the same private website bridge as support. It carries no identities.
type LobbyBoard struct {
	Total, Responding int
	Games             []struct {
		Title                    string
		Rooms, Players, Capacity int
	}
}

func (c *Client) LobbyBoard(ctx context.Context) (LobbyBoard, error) {
	var board LobbyBoard
	copyClient := *c
	h := http.Client{}
	if c.HTTP != nil {
		h = *c.HTTP
	}
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	copyClient.HTTP = &h
	err := copyClient.doJSON(ctx, "GET", "/internal/community/lobby-board", nil, &board)
	return board, err
}
