package fm6

import "fm6mp/encore/lsp"

// Built-in schemas of the calls this adapter answers itself, so that the server needs no research file to sign a game in. Each one is the
// descriptor dump of FM6 1.0.0.44 (field names and types only; descriptor RVA in the comment) [C], in the dump grammar that
// lsp.NormalizeSpec reads. Calls whose results are "-" have no _Results descriptor: the answer is an empty OK frame.
var builtins = []struct{ service, method, params, results string }{
	// User.Logon (wrapper 0x631190; descriptors 0x103b290 / 0x103b350), sent by Xls::LspAuthenticator::vfunc_3 0x614de0.
	{"Forza.WebServices.User", "Logon",
		"loginData{xuid:u64,gamerTag:string(32),userTier:i32,region:i32,locale:i32,LCID:i32,ipAddress:u32,machineId:u64,macAddress:blob(6),ageGroup:u8,clientProfile{profileId:blob(24),transactionCount:i32},titleVersion:i32,currentCareerLevel:u32,currentBadgeId:i16,currentPlayerTitleId:i16,friendXuids[u64],gameCarIds[guid]}",
		"responseData{isProfileValid:bool,lastOnlineProfileUpdateAllTablesTranId:i32,permissions[{methodId:i32,tier:i32,isEnabled:bool,access:i32}],featureAreasBanMask:u32,userFlags:u8,upsellOfferId:i64,upsellText:string(602),vipOfferIds[i64],userData{qwXuid:u64,wzGamerTag:string(32),flags:u8,clubId:i32,clubTag:string(10),clubTopTierCount:i32,roleInClub:i32,acceptsClubInvites:bool,currentCareerLevel:u32,currentBadgeId:i16,currentPlayerTitleId:i16,currentDriverModelId:u32,region:i16},notificationNonce:u16,notificationPollIntervalSeconds:i32,defaultFriendsPollIntervalSeconds:u32,maxFriendsPollIntervalSeconds:u32,notificationCategories[{type:i32,name:string(128),description:string(512),backgroundImageFileId:i32}],gameplayLogConfig{Enabled:bool,FlushInterval:u32,Throttle:blob(24)},carsToUnshareFromGame[guid],defaultTimeoutMs:i32,defaultContentTimeoutMs:i32,defaultInGameTimeoutMs:i32,makeDiscounts[{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,MakeId:i32,OfferId:i32}],carDiscounts[{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,CarId:i32,OfferId:i32}],allCarDiscount{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,OfferId:i32},makePartsDiscounts[{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,MakeId:i32,OfferId:i32}],carPartsDiscounts[{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,CarId:i32,OfferId:i32}],allPartsDiscount{TokenDiscountAmount:f32?,CreditDiscountAmount:f32?,StartDate:datetime,EndDate:datetime,OfferId:i32},featuredUserEntries[u32]}"},
	// User.GetPermissionsTable (0x6245b0; 0x103af90 / 0x103b110), called by Features::LookupFeaturePermission 0x62b610.
	{"Forza.WebServices.User", "GetPermissionsTable", "maxPermissions:u32",
		"permissions[{methodId:i32,tier:i32,isEnabled:bool,access:i32}],featureAreasBanMask:u32,userFlags:u8"},
	// GameSettings.GetGameSettings (0x625760; results 0x103e1b0).
	{"Forza.WebServices.GameSettings", "GetGameSettings", "-",
		"gameSettings{CardsFeatureSettings{TokensEnabledForPacks:bool},EconomyFeatureSettings{TokensEnabled:bool},DrivatarFeatureSettings{MaximumLiveriesPerRace:i32},MultiplayerFeatureSettings{RoundTripTimeThreshold:i32,KillHardwareOnChatFailure:bool,PlayerThrottlePercentage:i32,SoftServerLatencyCap:i32,HardServerLatencyCap:i32}}"},
	// Notifications (wrappers 0x634ab0-0x634f70; descriptors 0x1088f00-0x1089620).
	{"Xls.WebServices.Notifications", "StartNewSession", "-", "nonce:u16,nextRetrieveSeconds:i32"},
	{"Xls.WebServices.Notifications", "RetrieveForUser", "nonce:u16,maxResults:i32,cbParameterBlockSize:i32",
		"results[{id:i64,xuidRecipient:u64,notificationType:i16,hasThumbnail:bool,isRead:bool,deleteAction:i32,expirationDate:i64,sentDate:i64,cbParameters:i16}],parameterBlock:blob,nextRetrieveSeconds:i32,reconcileActiveNotifications:bool,activeNotificationIds[i64]"},
	{"Xls.WebServices.Notifications", "MarkRead", "notificationId:i64", "-"},
	{"Xls.WebServices.Notifications", "Clear", "notificationId:i64", "-"},
	// X.User.SetFriends (0x5f6310; 0x10319e0), sent by Online::SetFriendsWhenLspLoggedIn.
	{"Xls.WebServices.User", "SetFriends", "friendXuids[u64]", "-"},
	// Profile and player card writes after sign-in.
	{"Forza.WebServices.User", "SetPlayerCardInfo", "currentCareerLevel:u32,currentBadgeId:i16,currentPlayerTitleId:i16", "-"},
	{"Forza.WebServices.User", "UpdateProfileCheckpoint", "clientProfile{profileId:blob(24),transactionCount:i32},titleVersion:i32", "-"},
	{"Forza.WebServices.User", "ValidateProfileCheckpoint", "clientProfile{profileId:blob(24),transactionCount:i32},titleVersion:i32", "-"},
	{"Forza.WebServices.GameplayLog", "Write", "sessionTime:u32,count:i32,entries:blob", "-"},
	// OnlineProfile.UpdateAll / UpdateAllTables (0x625050 / 0x6252f0) carry the whole profile (3.6 and 3.9 KB of
	// schema); they have no results. Without the schema table their bodies are logged raw and answered with an empty OK frame.
	{"Forza.WebServices.OnlineProfile", "UpdateAll", "-", "-"},
	{"Forza.WebServices.OnlineProfile", "UpdateAllTables", "-", "-"},
	// Credits the server pays: none yet.
	{"Forza.WebServices.User", "RetrieveOnlineCredits", "unused:bool", "credit:u32"},
	{"Forza.WebServices.DailyCreditBonus", "GetPayout", "-",
		"dailyPayout{DrivatarPayout:u32,NumberOfRaces:u32,StorefrontLiveryPayout:u32,StorefrontLayerGroupPayout:u32,StorefrontTuningPayout:u32,StorefrontPhotoDownloads:u32,StorefrontReplayDownloads:u32,HopperPayout:u32}"},
	// Xls.WebServices.Transaction.Reconcile is the core's (encore/lsp/tx.go); its FM6 descriptors are 0x1038df0 / 0x1038f10.
	{"Xls.WebServices.Transaction", "Reconcile", "transactionId:guid,cbBufferSize:i32", "WebRequestPayload:blob,cbMaxAvailable:i32"},
}

// addBuiltins adds the built-in schemas; for OnlineProfile the schema table's (when loaded) is kept, since it decodes the profile.
func addBuiltins(cat *lsp.Catalogue) {
	for _, b := range builtins {
		if b.service == "Forza.WebServices.OnlineProfile" && cat.Has(b.service, b.method) {
			continue
		}
		cat.MustAdd(b.service, b.method, b.params, b.results)
	}
}
