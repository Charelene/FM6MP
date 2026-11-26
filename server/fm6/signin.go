package fm6

import (
	"fmt"
	"unicode/utf8"

	"fm6mp/encore/lsp"
	"fm6mp/encore/xtsw"
)

// Sign-in and the calls the game makes right after it.
//
// What gates FM6's online screens [C unless tagged]:
//   - FUN_140d02c8c (0xd02c8c) is the check the user-content screens call (CarColorSelect::vfunc_153 0xb9823c, LiveryEverymanDesignSelect,
//     LiverySaveOnExit and five more callers): 6 when FUN_140592978 says no, 4 when Online::IsLspLoggedIn (0x257948) is false, 2 when
//     FUN_14062b5d0 finds bit 0 of featureAreasBanMask set (error 0x8051000C), else 0. So a successful Logon with a ban mask of 0 opens
//     them.
//   - The permissions loader (Network::PermissionsLoader 0x62b500, Features::LookupFeaturePermission 0x62b610) calls
//     User.GetPermissionsTable with room for 0x100 entries and keeps featureAreasBanMask at +0x10ac and userFlags at +0x10b0. Its four
//     direct callers all ask for methodId 0, which only refreshes the table, so no per-method entry is read on those paths; other readers
//     are not traced [I]. The server sends every id enabled, as FH3MP does.
//   - userFlags is OR'd into the player's flags byte (+0x228 of the player data) by CPlayer::vfunc_67 0xab9418 through FUN_14062b830; its
//     bits are not named, so the server sends 0.

const (
	maxPermissions      = 256 // the loader's buffer: 0x100 entries of 16 bytes from +0xa8 to +0x10a8 [C]
	maxGamerTagRunes    = 15  // wzGamerTag is string(32): 16 UTF-16 units with the terminator [I, FH3MP]
	throttleBytes       = 24  // gameplayLogConfig.Throttle is blob(24) [C]
	notifPollSeconds    = 30
	friendsPollSeconds  = 60
	maxFriendsPollSecs  = 300
	defaultTimeoutMs    = 30000 // the FH3MP server's values; the client's own defaults were not traced in FM6 [I]
	defaultContentMs    = 40000
	defaultInGameTimeMs = 30000
)

func clampRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func permissionList() []any {
	out := make([]any, 0, maxPermissions-1)
	for i := 1; i < maxPermissions; i++ {
		out = append(out, xtsw.NewStruct().Set("methodId", int64(i)).Set("tier", int64(0)).Set("isEnabled", true).Set("access", int64(0)))
	}
	return out
}

func registerSignIn(s *lsp.Server) {
	s.Register("Forza.WebServices.User", "Logon", logon)
	s.Register("Forza.WebServices.User", "GetPermissionsTable", func(c *lsp.Ctx) (*xtsw.Struct, error) {
		list := permissionList()
		if c.Req != nil {
			if m := int(c.Req.Int("maxPermissions")); m > 0 && m < len(list) {
				list = list[:m]
			}
		}
		return xtsw.NewStruct().Set("permissions", list).Set("featureAreasBanMask", int64(0)).Set("userFlags", int64(0)), nil
	})
	s.Register("Forza.WebServices.GameSettings", "GetGameSettings", getGameSettings)
	s.Register("Xls.WebServices.Notifications", "StartNewSession", func(c *lsp.Ctx) (*xtsw.Struct, error) {
		return xtsw.NewStruct().Set("nonce", int64(1)).Set("nextRetrieveSeconds", int64(notifPollSeconds)), nil
	})
	s.Register("Xls.WebServices.Notifications", "RetrieveForUser", func(c *lsp.Ctx) (*xtsw.Struct, error) {
		res := xtsw.DefaultStruct(c.Call.Results)
		res.Set("nextRetrieveSeconds", int64(notifPollSeconds)) // 0 would make the client poll in a tight loop [I, FH3MP]
		res.Set("reconcileActiveNotifications", true)
		return res, nil
	})
}

// logon answers Forza.WebServices.User.Logon. With accounts the account is the player: a game whose own xuid is another one plays another
// profile than the account's cloud save and is refused.
func logon(c *lsp.Ctx) (*xtsw.Struct, error) {
	xuid := c.UserID
	tag := ""
	var level, badge, title, region int64
	if c.Req != nil {
		lg := c.Req.Sub("loginData")
		if lg == nil {
			return nil, fmt.Errorf("Logon request without loginData")
		}
		if x := lg.Uint("xuid"); x != 0 {
			xuid = x
		}
		tag = lg.Str("gamerTag")
		level, badge, title, region = lg.Int("currentCareerLevel"), lg.Int("currentBadgeId"), lg.Int("currentPlayerTitleId"), lg.Int("region")
	}
	if a := c.Account; a != nil {
		if xuid != a.XUID {
			return nil, &xtsw.Error{Code: 1, Text: fmt.Sprintf("fm6mp: this game plays as %#x but is signed in as %#x", xuid, a.XUID)}
		}
		tag = a.GamerTag
	}
	if xuid == 0 {
		return nil, &xtsw.Error{Code: 1, Text: "fm6mp: Logon without an xuid"}
	}
	if tag = clampRunes(tag, maxGamerTagRunes); tag == "" {
		tag = "Player"
	}
	c.Srv.NoteGamerTag(xuid, tag)
	if region < -0x8000 || region > 0x7FFF { // userData.region is i16, loginData.region i32
		region = 0
	}
	if level < 0 {
		level = 0
	}
	resF := c.Call.Results[0].Fields
	userData := xtsw.DefaultStruct(field(resF, "userData").Fields)
	userData.Set("qwXuid", xuid)
	userData.Set("wzGamerTag", tag)
	userData.Set("currentCareerLevel", level)
	userData.Set("currentBadgeId", badge)
	userData.Set("currentPlayerTitleId", title)
	userData.Set("region", region)

	res := xtsw.DefaultStruct(resF) // discounts empty, upsell none, no cars to unshare, no featured users
	res.Set("isProfileValid", true)
	res.Set("permissions", permissionList())
	res.Set("featureAreasBanMask", int64(0))
	res.Set("userFlags", int64(0))
	res.Set("userData", userData)
	res.Set("notificationNonce", int64(1))
	res.Set("notificationPollIntervalSeconds", int64(notifPollSeconds))
	res.Set("defaultFriendsPollIntervalSeconds", int64(friendsPollSeconds))
	res.Set("maxFriendsPollIntervalSeconds", int64(maxFriendsPollSecs))
	// No Message Center categories yet: their type numbers and the client's capacity for them are not traced in FM6 (FH3 keeps 9).
	res.Set("notificationCategories", []any{})
	res.Set("gameplayLogConfig", xtsw.NewStruct().Set("Enabled", false).Set("FlushInterval", int64(60)).Set("Throttle", make([]byte, throttleBytes)))
	res.Set("defaultTimeoutMs", int64(defaultTimeoutMs))
	res.Set("defaultContentTimeoutMs", int64(defaultContentMs))
	res.Set("defaultInGameTimeoutMs", int64(defaultInGameTimeMs))
	return xtsw.NewStruct().Set("responseData", res), nil
}

func field(fields []*xtsw.Field, name string) *xtsw.Field {
	for _, f := range fields {
		if f.Name == name {
			return f
		}
	}
	panic("no field " + name)
}

// GameSettings are the switches of GameSettings.GetGameSettings. GameSettingsManager::vfunc_0 (0xa4f20c) copies the answer
// (+0xf0..+0x108) over the live values (+0x10c..+0x124); FUN_140a4e02c (0xa4e02c) sets the live values to TokensEnabledForPacks false,
// TokensEnabled false, MaximumLiveriesPerRace 23, RoundTripTimeThreshold 300, KillHardwareOnChatFailure false,
// PlayerThrottlePercentage 0, SoftServerLatencyCap 300, HardServerLatencyCap 700 [C values; the field order of the copy matches the
// descriptor's, which names them, I].
type GameSettings struct {
	TokensEnabledForPacks     bool
	TokensEnabled             bool
	MaximumLiveriesPerRace    int64
	RoundTripTimeThreshold    int64
	KillHardwareOnChatFailure bool
	PlayerThrottlePercentage  int64
	SoftServerLatencyCap      int64
	HardServerLatencyCap      int64
}

// ClientDefaults are the values the game starts with (above). Tokens were Microsoft-store currency; there is no store, so they stay off.
var ClientDefaults = GameSettings{MaximumLiveriesPerRace: 23, RoundTripTimeThreshold: 300, SoftServerLatencyCap: 300, HardServerLatencyCap: 700}

func getGameSettings(c *lsp.Ctx) (*xtsw.Struct, error) {
	g := ClientDefaults
	return xtsw.NewStruct().Set("gameSettings", xtsw.NewStruct().
		Set("CardsFeatureSettings", xtsw.NewStruct().Set("TokensEnabledForPacks", g.TokensEnabledForPacks)).
		Set("EconomyFeatureSettings", xtsw.NewStruct().Set("TokensEnabled", g.TokensEnabled)).
		Set("DrivatarFeatureSettings", xtsw.NewStruct().Set("MaximumLiveriesPerRace", g.MaximumLiveriesPerRace)).
		Set("MultiplayerFeatureSettings", xtsw.NewStruct().
			Set("RoundTripTimeThreshold", g.RoundTripTimeThreshold).
			Set("KillHardwareOnChatFailure", g.KillHardwareOnChatFailure).
			Set("PlayerThrottlePercentage", g.PlayerThrottlePercentage).
			Set("SoftServerLatencyCap", g.SoftServerLatencyCap).
			Set("HardServerLatencyCap", g.HardServerLatencyCap))), nil
}
