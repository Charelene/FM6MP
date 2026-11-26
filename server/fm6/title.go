// Package fm6 is the Forza Motorsport 6 adapter of the Encore server: the title's facts, the schemas and handlers of its LSP calls, and its
// online policy. The shared core (fm6mp/encore/...) knows no game; everything here is FM6 build 1.0.0.44 (package Monument).
//
// Evidence tags in the comments: [C] read in the decompile, the exe bytes or a shipped file; [I] inferred from code shape, names or the
// FH2/FH3 servers; [G] a guess. Addresses are RVAs from image base 0x140000000 of forza_durango_release_final.exe 1.0.0.44
// (SHA-256 01ee5446d7d5afa655daf87751e63f9c2bff1e713236037ca2a9b6300642dbcf). Notes and evidence: Forza Wiki, page "FM6 online sign-in
// server" under Forza Motorsport 6.
package fm6

import (
	"fm6mp/encore/lsp"
)

// Title facts [C]: package manifest and the exe.
const (
	TitleID   = 0x64F9397E
	SCID      = "417d0100-b230-41cf-975d-3eaa64f9397e"
	ExeSHA256 = "01ee5446d7d5afa655daf87751e63f9c2bff1e713236037ca2a9b6300642dbcf" // forza_durango_release_final.exe 1.0.0.44
	// LSPHost and LSPPath are the retail row of Xls::ForzaTransportConfig (table 0x19475c0) [C]: where the game sends its LSP calls.
	LSPHost = "gameservices.fm6.forzamotorsport.net"
	LSPPath = "/Services.FM6Release/o.xtsw"
)

// Title is the core's description of FM6.
var Title = lsp.Title{Name: "Forza Motorsport 6", Slug: "fm6mp", TitleID: TitleID, SaveMagic: "FM6S1\n"}

// Prefixes resolve the descriptor names of the FM6 schema table to service classes (longest first). The classes are the
// "<Class>, <Assembly>" strings the wrappers pass to Xls::InvokeService 0x5f5b70 [C]: Forza.WebServices.* and Xls.WebServices.*.
var Prefixes = []lsp.Prefix{
	{Name: "WebServicesNotifications", Service: "Xls.WebServices.Notifications"},
	{Name: "ForzaWebServicesOnlineProfile", Service: "Forza.WebServices.OnlineProfile"},
	{Name: "ForzaWebServicesNotifications", Service: "Forza.WebServices.Notifications"},
	{Name: "ForzaWebServicesGameplayLog", Service: "Forza.WebServices.GameplayLog"},
	{Name: "ForzaWebServicesScoreboard", Service: "Forza.WebServices.Scoreboard"},
	{Name: "ForzaWebServicesDrivatar", Service: "Forza.WebServices.Drivatar"},
	{Name: "ForzaStorefrontLayerGroup", Service: "Forza.WebServices.StorefrontLayerGroup"},
	{Name: "ForzaStorefrontTuning", Service: "Forza.WebServices.StorefrontTuning"},
	{Name: "ForzaStorefrontLivery", Service: "Forza.WebServices.StorefrontLivery"},
	{Name: "ForzaStorefrontReplay", Service: "Forza.WebServices.StorefrontReplay"},
	{Name: "ForzaStorefrontPhoto", Service: "Forza.WebServices.StorefrontPhoto"},
	{Name: "ForzaContentVersioning", Service: "Forza.WebServices.ContentVersioning"},
	{Name: "ForzaDailyCreditBonus", Service: "Forza.WebServices.DailyCreditBonus"},
	{Name: "ForzaLargeFileUpload", Service: "Forza.WebServices.LargeFileUpload"},
	{Name: "ForzaLiveMarketplace", Service: "Forza.WebServices.LiveMarketplace"},
	{Name: "ForzaLiveThunderhead", Service: "Forza.WebServices.LiveThunderhead"},
	{Name: "ForzaGiftLayerGroup", Service: "Forza.WebServices.GiftLayerGroup"},
	{Name: "ForzaLiveServices", Service: "Forza.WebServices.LiveServices"},
	{Name: "ForzaBroadcasting", Service: "Forza.WebServices.Broadcasting"},
	{Name: "ForzaGameSettings", Service: "Forza.WebServices.GameSettings"},
	{Name: "ForzaTemperament", Service: "Forza.WebServices.Temperament"},
	{Name: "ForzaGiftLivery", Service: "Forza.WebServices.GiftLivery"},
	{Name: "ForzaGiftTuning", Service: "Forza.WebServices.GiftTuning"},
	{Name: "ForzaGiftReplay", Service: "Forza.WebServices.GiftReplay"},
	{Name: "ForzaGiftPhoto", Service: "Forza.WebServices.GiftPhoto"},
	{Name: "ForzaDLCMetadata", Service: "Forza.WebServices.DLCMetadata"},
	{Name: "ForzaStorefront", Service: "Forza.WebServices.Storefront"},
	{Name: "ForzaSharedCar", Service: "Forza.WebServices.SharedCar"},
	{Name: "ForzaAuction", Service: "Forza.WebServices.Auction"},
	{Name: "ForzaGifting", Service: "Forza.WebServices.Gifting"},
	{Name: "ForzaHopper", Service: "Forza.WebServices.Hopper"},
	{Name: "ForzaCards", Service: "Forza.WebServices.Cards"},
	{Name: "ForzaUser", Service: "Forza.WebServices.User"},
	{Name: "Transaction", Service: "Xls.WebServices.Transaction"},
	{Name: "Content", Service: "Xls.WebServices.Content"},
	{Name: "User", Service: "Xls.WebServices.User"},
}

// Options configure the FM6 server.
type Options struct {
	// SchemaTable is the full descriptor table (online-services-xls-schemas.tsv, research data that stays on the research machine); "" =
	// built-in schemas only. Built-ins win over the table for the calls this adapter answers itself.
	SchemaTable string
	Policy      Policy
}

// NewServer builds the FM6 server: catalogue, handlers and policy. skipped lists the schema-table rows that did not load.
func NewServer(log *lsp.Logger, opt Options) (s *lsp.Server, skipped []string, err error) {
	cat := lsp.NewCatalogue()
	if opt.SchemaTable != "" {
		if _, skipped, err = cat.LoadSchemaTable(opt.SchemaTable, Prefixes); err != nil {
			return nil, nil, err
		}
	}
	addBuiltins(cat)
	s = lsp.New(Title, cat, log)
	registerSignIn(s)
	opt.Policy.apply(s)
	return s, skipped, nil
}
