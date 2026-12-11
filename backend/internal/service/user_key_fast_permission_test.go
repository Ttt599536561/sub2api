//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUserKeyFastPermission_CreateGroupConflicts(t *testing.T) {
	for _, field := range []string{"force_openai_fast", "force_openai_ultrafast", "free_openai_fast"} {
		t.Run(field, func(t *testing.T) {
			input := &CreateGroupInput{Name: "new", Platform: PlatformOpenAI, RateMultiplier: 1, AllowUserKeyFast: true}
			switch field {
			case "force_openai_fast":
				input.ForceOpenAIFast = true
			case "force_openai_ultrafast":
				input.ForceOpenAIUltrafast = true
			case "free_openai_fast":
				input.FreeOpenAIFast = true
			}
			repo := &groupRepoStubForAdmin{}
			svc := &adminServiceImpl{groupRepo: repo}
			_, err := svc.CreateGroup(context.Background(), input)
			require.ErrorContains(t, err, field)
			require.Nil(t, repo.created)
		})
	}
}

func TestUserKeyFastPermission_KeyOwnerAndGrant(t *testing.T) {
	key := &APIKey{ID: 10, UserID: 7, GroupID: new(int64(3)), Group: &Group{ID: 3, Platform: PlatformOpenAI}}
	svc, repo := newUpdateFieldsAPIKeyService(key)
	req := UpdateAPIKeyRequest{UserFastEnabled: new(true), ExpectedGroupID: key.GroupID}
	ctx := context.Background()
	_, err := svc.Update(ctx, key.ID, 77, req)
	require.ErrorIs(t, err, ErrInsufficientPerms)
	_, err = svc.Update(ctx, key.ID, key.UserID, req)
	require.ErrorIs(t, err, ErrUserFastNotAllowed)
	require.Empty(t, repo.updateFields)
	key.Group.AllowUserKeyFast = true
	got, err := svc.Update(ctx, key.ID, key.UserID, req)
	require.NoError(t, err)
	require.True(t, got.UserFastEnabled)
	require.Equal(t, []APIKeyUpdateFields{{UserFastEnabled: true, ExpectedGroupID: key.GroupID}}, repo.updateFields)
	// Older clients save their own fields without resetting existing consent.
	key.UserFastEnabled = true
	got, err = svc.Update(ctx, key.ID, key.UserID, UpdateAPIKeyRequest{Name: new("new name")})
	require.NoError(t, err)
	require.True(t, got.UserFastEnabled)
	require.Equal(t, APIKeyUpdateFields{Name: true}, repo.updateFields[1])
	key.GroupID, key.Group = nil, nil
	req.ExpectedGroupID = nil
	_, err = svc.Update(ctx, key.ID, key.UserID, req)
	require.ErrorIs(t, err, ErrUserFastNotAllowed)
}

func TestUserKeyFastConsentRequiresDisplayedGroup(t *testing.T) {
	group := &Group{ID: 8, Platform: PlatformOpenAI, AllowUserKeyFast: true}
	key := &APIKey{ID: 10, UserID: 7, GroupID: &group.ID, Group: group}
	svc, repo := newUpdateFieldsAPIKeyService(key)
	for _, req := range []UpdateAPIKeyRequest{
		{UserFastEnabled: new(true)},
		{UserFastEnabled: new(true), ExpectedGroupID: new(int64(7))},
		{UserFastEnabled: new(false), ExpectedGroupID: new(int64(7))},
	} {
		_, err := svc.Update(context.Background(), key.ID, key.UserID, req)
		require.ErrorIs(t, err, ErrFastGroupChanged)
	}
	require.Empty(t, repo.updateFields)
	require.False(t, key.UserFastEnabled)
}
