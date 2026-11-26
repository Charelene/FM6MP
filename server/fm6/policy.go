package fm6

import (
	"errors"
	"net/http"
	"strings"

	"fm6mp/encore/lsp"
)

// ExeHeader carries the SHA-256 of the running game exe, as the client side measured it (lower-case hex).
const ExeHeader = "X-Encore-Exe-SHA256"

// Policy is what the FM6 server allows. The user's rule for now (2026-11-26): no modified game, since FM6 is a motorsport game; the
// game's own "Mods" card packs stay allowed (decided the same day).
type Policy struct {
	// InGameMods allows the game's own "Mods" (the collectible boost cards: MODS, F560_CardSlotSelect, F565_BuyCardPackPopup) online.
	// On: the server does not shut the feature out. Cards.GetCardsRuleset still answers with an error until a ruleset of record exists,
	// so the game keeps the rules it has instead of an all-empty answer [I]. Off: the same call is refused as a policy. The token spend
	// (User.TwoPhaseConsumeForzaAsset) is refused either way: tokens are off in the client defaults (0xa4e02c) and nothing sells them.
	InGameMods bool
	// RetailOnly refuses every game request whose client does not report the retail 1.0.0.44 exe in ExeHeader. This is a policy check of
	// what the client side reports, not proof: a modified client side can lie. It keeps honest setups with a modified exe out.
	RetailOnly bool
}

// DefaultPolicy is the user's rule: the retail exe only, the game's own Mods card packs allowed.
var DefaultPolicy = Policy{InGameMods: true, RetailOnly: true}

func (p Policy) apply(s *lsp.Server) {
	// Reads whose empty success the game would keep in place of data it ships with or caches: answer with an error so it keeps what it has
	// (the FH2MP rule; the versioned-item reads crash FH3 on an all-default answer) [I for FM6].
	for _, m := range [][2]string{
		{"Forza.WebServices.Drivatar", "GetDrivatarsForCache"},
		{"Forza.WebServices.Drivatar", "GetDrivatarInformationForRace"},
		{"Forza.WebServices.Drivatar", "GetDrivatarInformationForTrack"},
		{"Forza.WebServices.Gifting", "RetrieveCarGift"},
		{"Forza.WebServices.Gifting", "RetrieveCreditsGift"},
		{"Forza.WebServices.GiftLivery", "Create"},
		{"Forza.WebServices.GiftTuning", "Create"},
		{"Forza.WebServices.GiftLayerGroup", "Create"},
		{"Forza.WebServices.ContentVersioning", "RetrieveVersionedLiveryById"},
		{"Forza.WebServices.ContentVersioning", "RetrieveVersionedLayerGroupById"},
		{"Forza.WebServices.ContentVersioning", "RetrieveVersionedTuneById"},
	} {
		s.Fail(m[0], m[1], "not served yet")
	}
	// The card-pack rules (Cards.GetCardsRuleset 0x620680, from a CardRules lambda 0xa25c68) and the token spend that buys packs
	// (User.TwoPhaseConsumeForzaAsset, Forza::ConsumeAssetTask) [C calls]. GameSettings keeps TokensEnabled and TokensEnabledForPacks off.
	if p.InGameMods {
		s.Fail("Forza.WebServices.Cards", "GetCardsRuleset", "no card ruleset is served yet; the game keeps its own")
	} else {
		s.Fail("Forza.WebServices.Cards", "GetCardsRuleset", "Mods are off on this server")
	}
	s.Fail("Forza.WebServices.User", "TwoPhaseConsumeForzaAsset", "tokens are off on this server")
	if p.RetailOnly {
		s.ClientCheck = checkRetailExe
	}
}

var errNotRetail = errors.New("this server accepts the unmodified Forza Motorsport 6 1.0.0.44 only")

func checkRetailExe(r *http.Request) error {
	if strings.ToLower(strings.TrimSpace(r.Header.Get(ExeHeader))) != ExeSHA256 {
		return errNotRetail
	}
	return nil
}
