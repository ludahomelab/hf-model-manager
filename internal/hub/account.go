package hub

import (
	"context"
	"errors"
	"strings"
)

// Account is the entire public projection of whoami-v2. Its raw response can
// contain unrelated private details and must never cross the app boundary.
type Account struct {
	Name, Role string
}

func (c *Client) Account(ctx context.Context) (Account, error) {
	var who struct {
		Name string
		Auth struct{ AccessToken struct{ Role string } }
	}
	if _, err := c.get(ctx, "/api/whoami-v2", &who); err != nil {
		return Account{}, err
	}
	role := who.Auth.AccessToken.Role
	if who.Name == "" || role == "" || c.token == "" || strings.Contains(who.Name, c.token) || strings.Contains(role, c.token) {
		return Account{}, errors.New("invalid Hub account response")
	}
	return Account{who.Name, role}, nil
}
