package zitadel

import (
	"context"
	"log/slog"

	objectpb "github.com/zitadel/zitadel-go/v3/pkg/client/zitadel/object/v2"
	userpb "github.com/zitadel/zitadel-go/v3/pkg/client/zitadel/user/v2"

	"github.com/liverty-music/backend/internal/infrastructure/zitadel/route"
)

// IdentityName is the name a person's identity holds at Zitadel.
type IdentityName struct {
	// ID is the identity's id (the provider user ID of its User).
	ID string
	// GivenName, FamilyName and DisplayName are the three name fields.
	GivenName   string
	FamilyName  string
	DisplayName string
}

// IdentityNames reads and overwrites the names of the people's identities of
// one organization. It exists for the one-time program that moves those names
// to the User's full name (OpenSpec change
// separate-display-name-from-legal-name, design decision 6) and is deleted
// with it.
type IdentityNames struct {
	client userpb.UserServiceClient
}

// NewIdentityNames authenticates as the machine user whose key is at keyPath,
// like NewIdentityRemover.
func NewIdentityNames(ctx context.Context, r route.Route, keyPath string) (*IdentityNames, error) {
	conn, err := dial(ctx, r, keyPath)
	if err != nil {
		return nil, err
	}
	return &IdentityNames{client: userpb.NewUserServiceClient(conn.ClientConn)}, nil
}

// identityPageSize is how many identities one request lists.
const identityPageSize = 100

// List returns the names of every person's identity of the organization, the
// machine users left out.
//
// # Possible errors
//
//   - Unavailable: Zitadel cannot be reached.
//   - Internal: any other failure.
func (n *IdentityNames) List(ctx context.Context, orgID string) ([]IdentityName, error) {
	var names []IdentityName
	for offset := uint64(0); ; offset += identityPageSize {
		res, err := n.client.ListUsers(ctx, &userpb.ListUsersRequest{
			Query:         &objectpb.ListQuery{Offset: offset, Limit: identityPageSize, Asc: true},
			SortingColumn: userpb.UserFieldName_USER_FIELD_NAME_CREATION_DATE,
			Queries: []*userpb.SearchQuery{
				{Query: &userpb.SearchQuery_OrganizationIdQuery{OrganizationIdQuery: &userpb.OrganizationIdQuery{OrganizationId: orgID}}},
				{Query: &userpb.SearchQuery_TypeQuery{TypeQuery: &userpb.TypeQuery{Type: userpb.Type_TYPE_HUMAN}}},
			},
		})
		if err != nil {
			return nil, wrapGRPC(err, "list zitadel users")
		}
		for _, u := range res.GetResult() {
			p := u.GetHuman().GetProfile()
			names = append(names, IdentityName{
				ID:          u.GetUserId(),
				GivenName:   p.GetGivenName(),
				FamilyName:  p.GetFamilyName(),
				DisplayName: p.GetDisplayName(),
			})
		}
		if len(res.GetResult()) < identityPageSize {
			return names, nil
		}
	}
}

// Overwrite sets the identity's given name, family name and display name to
// name and leaves the rest of its profile as it is.
//
// # Possible errors
//
//   - Unavailable: Zitadel cannot be reached.
//   - Internal: any other failure.
func (n *IdentityNames) Overwrite(ctx context.Context, id, name string) error {
	_, err := n.client.UpdateUser(ctx, &userpb.UpdateUserRequest{
		UserId: id,
		UserType: &userpb.UpdateUserRequest_Human_{Human: &userpb.UpdateUserRequest_Human{
			Profile: &userpb.UpdateUserRequest_Human_Profile{GivenName: &name, FamilyName: &name, DisplayName: &name},
		}},
	})
	if err != nil {
		return wrapGRPC(err, "overwrite zitadel user names", slog.String("provider_user_id", id))
	}
	return nil
}
