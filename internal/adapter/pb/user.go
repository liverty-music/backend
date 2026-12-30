package pb

import (
	"context"
	"errors"

	proto "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/entity/v1"
	userv1 "buf.build/gen/go/liverty-music/schema/protocolbuffers/go/liverty_music/rpc/user/v1"
	"connectrpc.com/connect/v2"
	"github.com/liverty-music/backend/internal/entity"
	"github.com/liverty-music/backend/pkg/authctx"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// FromUser converts domain User entity to protobuf User: its profile
// fields, and its display name, full name and phone number when set. It never carries the
// home's centroid or a verification level.
func FromUser(user *entity.User) *proto.User {
	if user == nil {
		return nil
	}

	pb := &proto.User{
		Id: &proto.UserId{
			Value: user.ID,
		},
		Email: &proto.Email{
			Value: user.Email,
		},
		ProviderUserId: &proto.User_ProviderUserId{
			Value: user.ProviderUserID,
		},
		EmailVerified:     user.EmailVerified,
		PreferredLanguage: user.PreferredLanguage,
	}
	if user.DisplayName != nil {
		pb.DisplayName = &proto.DisplayName{Value: *user.DisplayName}
	}
	if user.Home != nil {
		pb.Home = FromHome(user.Home)
	}
	if user.FullName != nil {
		pb.FullName = &proto.FullName{Value: *user.FullName}
	}
	if user.PhoneNumber != nil {
		pb.PhoneNumber = &proto.PhoneNumber{Value: *user.PhoneNumber}
	}
	if user.TimeZone != "" {
		pb.TimeZone = &proto.TimeZone{Value: user.TimeZone}
	}
	if user.LastLoginTime != nil {
		pb.LastLoginTime = timestamppb.New(*user.LastLoginTime)
	}
	return pb
}

// FromUserForAnnouncement converts a User for an announcement payload: as
// [FromUser], without the full name, the phone number and the display name.
func FromUserForAnnouncement(user *entity.User) *proto.User {
	pb := FromUser(user)
	if pb == nil {
		return nil
	}
	pb.FullName = nil
	pb.PhoneNumber = nil
	pb.DisplayName = nil
	return pb
}

// FromHome converts domain Home entity to protobuf Home.
func FromHome(home *entity.Home) *proto.Home {
	if home == nil {
		return nil
	}
	// The reference point stays on the server; a Home carries only its codes.
	return &proto.Home{
		CountryCode: home.CountryCode,
		Level_1:     home.Level1,
	}
}

// ToHome converts protobuf Home to domain Home entity.
func ToHome(pbHome *proto.Home) *entity.Home {
	if pbHome == nil {
		return nil
	}
	return &entity.Home{
		CountryCode: pbHome.CountryCode,
		Level1:      pbHome.Level_1,
	}
}

// GetClaimsFromContext extracts JWT claims from the authenticated context.
// Returns an error if the context is not authenticated or claims are missing.
func GetClaimsFromContext(ctx context.Context) (*authctx.Claims, error) {
	claims, ok := authctx.GetClaims(ctx)
	if !ok || claims == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "authentication required")
	}
	return claims, nil
}

// GetExternalUserID extracts the external user ID (subject claim) from the
// authenticated context. Returns CodeUnauthenticated if claims are missing
// or the subject claim is empty.
func GetExternalUserID(ctx context.Context) (string, error) {
	claims, err := GetClaimsFromContext(ctx)
	if err != nil {
		return "", err
	}
	if claims.Sub == "" {
		return "", connect.NewError(connect.CodeUnauthenticated, "token missing subject claim")
	}
	return claims.Sub, nil
}

// NewUserFromCreateRequest converts JWT claims and a CreateRequest to a domain NewUser.
//
// Security note: All identity fields (provider_user_id, email, email_verified) are
// extracted from validated JWT claims to prevent client-side identity tampering. The home,
// preferred_language and display_name fields are client-provided data accepted at signup.
// No name is taken from the sign-in identity.
//
// preferred_language is optional in the proto; an absent field returns an empty string
// via GetPreferredLanguage(), which is passed through to the entity as-is. The
// repository treats empty string as a NULL preferred_language in the database.
func NewUserFromCreateRequest(claims *authctx.Claims, req *userv1.CreateRequest) *entity.NewUser {
	if claims == nil {
		return nil
	}

	return &entity.NewUser{
		ProviderUserID:    claims.Sub,
		Email:             claims.Email,
		EmailVerified:     claims.EmailVerified,
		DisplayName:       ToDisplayName(req.DisplayName),
		Home:              ToHome(req.GetHome()),
		PreferredLanguage: req.GetPreferredLanguage(),
	}
}

// ToDisplayName converts a request's optional DisplayName: nil when the
// request has none. A message with an empty value is given, not absent, and
// breaks the display name rule.
func ToDisplayName(name *proto.DisplayName) *string {
	if name == nil {
		return nil
	}
	v := name.GetValue()
	return &v
}

// PersonalDetailsFromUpdateRequest returns the full name and phone number a
// UserService.Update request gives, nil for a value not given. It fails when
// neither is given, a given value is empty, or a given value breaks the User's
// personal details rule ([entity.ValidatePersonalDetails]); the caller wraps
// the error as InvalidArgument.
func PersonalDetailsFromUpdateRequest(req *userv1.UpdateRequest) (fullName, phoneNumber *string, err error) {
	if req.FullName == nil && req.PhoneNumber == nil {
		return nil, nil, errors.New("at least one of full_name and phone_number must be given")
	}
	if req.FullName != nil {
		v := req.GetFullName().GetValue()
		if v == "" {
			return nil, nil, errors.New("full_name must not be empty")
		}
		fullName = &v
	}
	if req.PhoneNumber != nil {
		v := req.GetPhoneNumber().GetValue()
		if v == "" {
			return nil, nil, errors.New("phone_number must not be empty")
		}
		phoneNumber = &v
	}
	if err := entity.ValidatePersonalDetails(fullName, phoneNumber); err != nil {
		return nil, nil, err
	}
	return fullName, phoneNumber, nil
}
