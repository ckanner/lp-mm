#!/bin/sh
# Never use a pre-existing service or user's default PostgreSQL settings.
set -eu
# Full run by default. CI runs the suite three times, each in its own random
# order, next to sixteen explicit mutation parts and checks every receipt.
case "$#:${1-}" in
  0:) set -- all ;;
  1:suite|1:repeat|1:again|1:first|1:second|1:third|1:fourth|1:fifth|1:sixth|1:seventh|1:eighth|1:ninth|1:tenth|1:eleventh|1:twelfth|1:thirteenth|1:fourteenth|1:fifteenth|1:sixteenth) ;;
  *)
    echo 'expected no arguments, suite, repeat, again, first, second, third, fourth, fifth, sixth, seventh, eighth, ninth, tenth, eleventh, twelfth, thirteenth, fourteenth, fifteenth or sixteenth' >&2
    exit 1
    ;;
esac
cd "$(dirname "$0")/.."
export GOWORK=off GOFLAGS='' GOPRIVATE=github.com/ckanner/lp-mm
test "$(go env GOVERSION)" = go1.27.5
: "${LPMM_TEST_DSN:?run inside with_pg19.sh or a disposable CI job}"
out=backend/artifacts/integration
mkdir -p "$out"
rm -f "$out/replay.log" "$out/mutations.log" "$out/monitor.json"
mutate() {
  if ! python3 -B -u scripts/pg_parts.py "$1" > "$out/mutations.log" 2>&1; then
    cat "$out/mutations.log" >&2
    exit 1
  fi
  cat "$out/mutations.log"
}
case "$1" in
  all) suite=suite ;;
  suite|repeat|again) suite=$1 ;;
  *)
    # Compile before the first mutation starts its own 60 seconds.
    (cd backend && go test -count=1 -tags=integration -run '^$' ./tests/integration)
    mutate "$1"
    exit
    ;;
esac
tags=integration
if [ -n "${LPMM_TEST_PG_BIN:-}" ]; then tags=integration,pgrestart; fi
(cd backend && go test -count=1 -race -tags=integration -run '^TestSignalStorage$' -v ./internal/bootstrap) > "$out/signal-storage.log"
grep -q '^--- PASS: TestSignalStorage ' "$out/signal-storage.log"
# Two random groups, each in its own process with its own 16 minutes.
if ! python3 -B scripts/pg_suite.py "$tags"; then
  cat "$out/replay.log" >&2
  exit 1
fi
if grep -q -- '--- SKIP:' "$out/replay.log"; then
  echo 'Skipped integration test' >&2
  exit 1
fi
for test in TestLastCapacityUnderContention TestG0Capacity TestG0Disconnect TestG0LateOutcomes \
    TestWalletDeposit TestWalletBooksStaySeparate TestWalletPostingGuards TestWalletMovementRefused TestWalletRegistry TestWalletPolicyRefused TestWalletMigration \
    TestWalletResumeFence TestWalletClientOpening TestWalletRouteFilters TestWalletPairTemplate TestWalletCashAccounts TestWalletHedgeAccounts TestWalletRegistryBinding \
    TestWalletAuthTables TestWalletEmailCase TestWalletAuthRaces TestWalletKYCTables TestWalletKYCRaces TestWalletChannelTables TestWalletChannelRaces \
    TestWalletInboxContract TestWalletInboxWorkers TestWalletInboxDeadlock TestWalletInboxSameNumber TestWalletInboxCrash TestWalletInboxConnectionLost TestWalletInboxKeys TestWalletInboxRefused TestWalletInboxReasons TestWalletInboxBacklogPlan \
    TestWalletSignIn TestWalletSignInRace TestWalletLocks TestWalletSignInKeys TestWalletLetters \
    TestWalletMissingKeys TestWalletNetworks TestWalletBusy TestWalletVerifyNeedsItsCustomer TestWalletLateLetters TestWalletCrowdedNetwork \
    TestWalletReset TestWalletPasswordChange TestWalletTotp TestWalletFundPassword TestWalletEmailChange TestWalletEmailChangeKeys TestWalletRecovery TestWalletNewKey TestWalletNewKeyRefuses \
    TestWalletNewKeyAfterMove TestWalletNewKeyElsewhere TestWalletNewKeyGap TestWalletNewKeyPapers TestWalletDraft TestWalletFundGuesses TestWalletCodeGuesses TestWalletLettersOfADay TestWalletResetUnderAttack TestWalletResetInSharedNetwork \
    TestWalletCashflowTables TestWalletCashflowRaces TestWalletPaymentReports TestWalletReversals TestWalletPayoutBounces TestWalletJournalLocks \
    TestWalletLateHoldPayments TestWalletLateHoldPaymentRaces TestWalletOverpayments TestWalletOverpaymentRaces TestWalletJournalAccounts TestWalletJournalsStayChecked \
    TestWalletPairedReviews TestWalletConsoleRoles TestWalletConsoleReview TestWalletConsoleApproval TestWalletConsoleProvider TestWalletConsolePairs TestWalletConsoleRaces TestWalletConsoleDeadlock TestWalletConsoleKeys TestWalletConsoleList \
    TestWalletRecoveryConsole TestWalletRecoveryGuards TestWalletRecoveryFund TestWalletReviewerLeaves TestWalletRecoveryDeadline TestWalletRecoveryRaces TestWalletRecoveryList \
    TestCatalogMigrationAndEntitlements TestCatalogEditorsSerialize TestLedgerAccountAndJournalContention TestLedgerAccountsAndCurrencyTrial \
    TestSpotContract TestLoopbackThrottle \
    TestVenueWindowBurst TestVenueWindowDrain \
    TestVenueWindowHalt TestVenueWindowHalt/halt TestVenueWindowHalt/retire TestVenueWindowHalt/expire TestVenueWindowHalt/late TestVenueWindowHalt/foreign \
    TestVenueWindowClockDenial TestVenueWindowClockDenial/contended TestVenueWindowClockDenial/inbound TestVenueWindowClockDenial/duplicate \
    TestVenueWindowMigration TestVenueWindowTrial TestVenueWindowSharedReserve TestVenueWindowIndependentLimits TestVenueWindowRenewal TestVenueWindowRetirement \
    TestVenueWindowUnknownCommit TestVenueWindowConcurrent TestVenueWindowClock TestVenueWindowWire TestVenueWindowLateReply TestVenueWindowLateReply/200 TestVenueWindowLateReply/429 \
    TestMarketSessionAndFences TestMarketDepthExpiryAndWriteFailure TestMarketLoopbackPersistence TestMarketReconnectAndOldWriterContend TestMarketOutageRequiresNewSession \
    TestIndependentCustomersCompete TestSharedPolicy TestBudgetCrossDay TestBudgetRecheckAfterWait TestBudgetDenomination \
    TestBudgetReversalAndAdmission TestBudgetCollateralIdentity TestBudgetDepositRace \
    TestFXGapReconnectAndDirection TestFXClosedHoursAndSpot TestFXAuthorityAndAtomicity \
    TestRiskCrossReplayAndRebuild TestRiskNetCustomerAndIndependentLegs TestRiskPortfolioSerialization TestRiskStopAndApproval TestRiskWakeRecovery \
    TestHedgeDuplicateAndReversal TestHedgeSharedStockAndRollback TestHedgeNoPartialReservation TestHedgeLedgerAuthority TestHedgeBlockedAtDeadline \
    TestHedgeDispatchQuota TestHedgeStaleBeforeWrite TestHedgeConcurrentSend TestHedgeProcessBoundaries TestHedgeReportOrderAndFees \
    TestHedgeTerminalBeforeDetails TestHedgeBookingRollback TestHedgeLateVenueFacts TestHedgeConcurrentReceipts TestHedgeTradeScope TestHedgeStockSnapshotOverlapsReport \
    TestIdentityLifecycle TestIdentityOneFactorAndLock TestIdentityMeterAndExpiry TestIdentityConcurrentBudget TestIdentityTransactionBoundary TestBrowserSessionTLS \
    TestOrderPricingReplayAndScopes TestOrderExpiryAndClosedQuote TestOrderRollbackAndCapacity TestOrderTraderAdjustments \
    TestStableAdmission TestStableAdmission/USDC TestStableAdmission/RLUSD TestStableDollarSettlement \
    TestClientLedgerOpening TestClientLedgerRoute TestClientLedgerObligation TestClientLedgerPriorStop TestClientLedgerPartial TestClientLedgerFirstEdit TestClientLedgerFirstEdit/first-close TestClientLedgerFirstEdit/first-route TestClientLedgerFirstEdit/dictionary-between TestClientLedgerManaged TestClientLedgerImpact \
    TestTradingLedgerFirstEdit TestTradingLedgerFirstEdit/first-route TestTradingLedgerFirstEdit/first-close \
    TestTradingLedgerPublish TestTradingLedgerManaged TestTradingLedgerPriorStop \
    TestClientLedgerOffsetPayments TestClientLedgerOffsetPayments/posted TestClientLedgerOffsetPayments/posting \
    TestBooksObligationCut TestOpsObligationReview TestOpsObligationReview/EARLY_DELIVERY TestOpsObligationReview/OVERDUE TestOpsObligationReview/DISPUTED \
    TestMonitorFacts TestMonitorSnapshot TestMonitorDeposit TestMonitorOverflow \
    TestBooksLegacyTrade TestBooksReplacementTrail TestBooksReplacementFX TestBooksReplacementAllocation TestBooksReplacementRace \
    TestBoardStockCut TestBoardStockSide TestBoardStockHold TestBoardStockReview TestBoardStockSnapshot TestBoardStockCut/expired TestBoardStockCut/future TestBoardStockCut/empty TestBoardStockCut/refresh TestBoardStockCut/dust TestBoardStockCut/ledger \
    TestRiskCustomerFlatBeforePlanning TestRiskBandBothSides TestRiskMirrorPending \
    TestRiskProtectedPrices TestRiskMinimumCrossing TestRiskForceAfterWait TestRiskStopAtLoss \
    TestOrderNotionalRecovery TestOrderPortfolioContention \
    TestFiatLegs TestFiatLegs/L01 TestFiatLegs/L02 TestFiatLegs/L03 TestFiatLegs/L06 \
    TestFiatLegsClosed TestFiatBooksAfterHours \
    TestCapacityWitness TestCapacityWitness/S01 TestCapacityWitness/S01-hard TestCapacityWitness/S02 \
    TestSettlementHKDMirror TestSettlementHKDMirror/BUY TestSettlementHKDMirror/SELL \
    TestBandOverlapAtExpiry TestBandOverlapAtExpiry/normal TestBandOverlapAtExpiry/minimum TestBandOverlapAtExpiry/protection \
    TestBandOverlapAtExpiry/stop TestBandOverlapAtExpiry/halt TestBandOverlapAtExpiry/flip \
    TestPendingMovementsLifecycle TestPendingMovementsGroups TestPendingMovementsIncomplete TestPendingMovementsPaging TestPendingMovementsChain \
    TestCheckupPreviewFiat TestCheckupPreviewCustomers TestCheckupPreviewBank TestCheckupPreviewRisk \
    TestPairSetup TestPairSetup/EUR TestPairSetup/JPY TestPairSetup/USD \
    TestPairSetupDetailBudget TestPairSetupApproval TestPairSetupApproval/already-authorized TestPairSetupApproval/five-tiers TestPairSetupApproval/mismatched-anchor \
    TestPairSetupApproval/missing-client TestPairSetupApproval/missing-leg TestPairSetupApproval/missing-limit TestPairSetupApproval/other-bank \
    TestPairSetupApproval/other-currency TestPairSetupApproval/repeated-subject TestPairSetupApproval/same-alias TestPairSetupApproval/unverified-account \
    TestPairSetupApproval/withdrawn TestPairSetupApproval/wrong-fx TestPairSetupAuthority TestPairSetupConcurrent \
    TestPairSetupConcurrent/independent TestPairSetupConcurrent/retry TestPairSetupDependencies TestPairSetupDependencies/bank \
    TestPairSetupDependencies/customer TestPairSetupDependencies/direction TestPairSetupDependencies/switch TestPairSetupDependencies/withdrawal \
    TestPairSetupDependenciesMissing TestPairSetupDependenciesMissing/clearing TestPairSetupDependenciesMissing/client TestPairSetupDependenciesMissing/frozen \
    TestPairSetupDependenciesMissing/single TestPairSetupDependenciesMissing/trading TestPairSetupExpiry TestPairSetupOtherRules TestPairSetupPriorFacts \
    TestPairSetupPriorFacts/orphan TestPairSetupPriorFacts/withdrawn TestPairSetupRevocation TestPairSetupRollback \
    TestCapacityDowngrade TestCapacityDowngrade/order TestCapacityDowngrade/rating TestLedgerIncome \
    TestTwoBookChoice TestTwoBookChoice/AB/BUY TestTwoBookChoice/AB/SELL TestTwoBookChoice/BA/BUY TestTwoBookChoice/BA/SELL \
    TestTwoBookChoice/B-first-in-lock-order/BUY TestTwoBookChoice/B-first-in-lock-order/SELL \
    TestRegistryHistoricalPrivacy TestRegistryUpgradeReplay \
    TestPegLease TestQuoteRejection TestOpsTradeAudit TestOpsTradeAuditSize TestQuoteAuditJourney \
    TestOrderHistoryAndAuthority TestOrderLinkGenerationAndEmergencyStop TestOrderFXQuoteAndLegs TestOrderDisconnectAndLostReply \
    TestOrderMultiQuoteBudget TestOrderManualSourceRecovery TestCashIdentityAndCorrections TestCashDepositLocksAndEligibility \
    TestCashManualFXAndVenue TestSettlementHKDTwoReceiptsAndReturn TestSettlementReverseSideAndEarlyDelivery TestSettlementConcurrency \
    TestSettlementDepositNotCashTwice TestHedgeControlEpoch TestHedgeRecoveryAfterKill TestHasOpenProbes TestReceiptImport TestHedgeProbeLeaseAndRollback \
    TestHedgeHaltUnderLoad TestHedgeResumeRejectsOldQueue TestHedgeGateRejectsUnverifiedBalance TestHedgeReportDisconnect \
    TestHedgeCommitToWire TestOrderDecisionAtClose \
    TestReconExchangeFX TestReconExchangeFX/open/clean TestReconExchangeFX/open/shift TestReconExchangeFX/offset/clean TestReconExchangeFX/offset/shift \
    TestReconExchangeFX/stable-BUY TestReconExchangeFX/stable-SELL \
    TestReconExchangeZeroNet TestReconExchangeZeroNet/exchange TestReconExchangeZeroNet/desk2 \
    TestReconExchangeTrading TestReconExchangeUpgrade TestReconExchangeCommission TestReconExchangeSubaccounts TestReconExchangeLegacy TestReconExchangeCommission/shared TestReconExchangeCommission/split \
    TestReconSchema TestReconAcknowledgedBeforeFill TestReconFXAcknowledgedBeforeFill TestReconMatchingAndNotes TestReconAllDiscrepancies TestStatementPagesAndAmendments \
    TestStatementLateTradeIndependentSource TestStatementVenueIsolation TestStatementSnapshotCut TestStatementJointBoard \
    TestBinanceResetKeepsUnknown TestBinanceCommission TestBinanceNetReconciliation TestBinanceFeeStopsAccount TestExternalProofRace \
    TestBitstampContract TestBitstampPairScope TestBitstampOriginalOrder TestDirectDecline \
    TestKrakenContract TestKrakenOriginalOrder TestKrakenPairScope \
    TestBooksLinkPages TestBooksWideJournal TestBooksReviewOperations TestBooksPagedReversal TestBooksFeeCorrection TestBooksFees TestBooksHistory TestBooksLegacyBrokerPosition \
    TestBooksFXNetting TestBooksRegisteredMovement TestBooksSnapshotAndCorrection TestBooksTransferFeeEvidence TestBooksTransferFeeVenue \
    TestBooksTwoSidedRelease TestFinanceConsoleBankRedaction TestFinanceConsoleConcurrentExport TestFinanceConsoleExport \
    TestFinanceConsoleRecon TestFinanceConsoleReversedVerification TestReconBoardBankContentionAndEvidence TestReconBoardConcurrentRegistration \
    TestReconBoardOrderOrigin TestReconBoardSeparateFrozen TestReconBoardMissingObligation TestReconBoardInternalCorrection TestReconBoardLegacyReceiptUpgrade TestReconBoardCashCutoff TestReconBoardCorrectionCutoff TestReconBoardMovementCutoff TestReconBoardOriginalChecksAndBlankScope TestReconBoardUnmapped TestReconBoardReversedExplanation \
    TestReconBoardSnapshotsAndStaleCorrection TestReconBoardMovementEvidence \
    TestMovementConsole TestMovementConsoleScopes TestMovementConsoleUpgrade TestPaymentCashAndCorrection \
    TestPaymentOwnTransferAndExchange TestPaymentDeliveryAndDeposit TestPaymentProofRaceAndRollback \
    TestPaymentUntrustedTransferAndClose TestPaymentChainTopUp TestPaymentStorageGuards TestPaymentBothSidesRequired \
    TestPaymentReversalForeignKeysDoNotBlockBalanceLocks TestPaymentBankToVenueWithFeeAsset TestPaymentProofRoleExclusive \
    TestOpsAcceptanceRevision TestOpsReadOnlyWrites TestOpsHealthRefreshTLS TestOpsAcceptanceMovementPreview \
    TestOpsAcceptanceTwoSides TestOpsAcceptanceNoTradeReversals TestOpsAcceptanceThreeChecks TestOpsAcceptanceBoardRecheck TestOpsAcceptanceConcurrentConfig \
    TestOpsAcceptanceVenueCorrection TestOpsAcceptancePartialFinance TestOpsAcceptanceCapitalOutReplay \
    TestOpsAcceptanceMissingPayee TestOpsAcceptanceChainHash TestOpsAcceptanceTransferReversal TestOpsAcceptanceConcurrentChainImport TestOpsAcceptanceConcurrentTransferReversal \
    TestLifecycleFundsAndHedge TestLifecycleLateFillAndRecon TestLifecycleCreditSwitchedOff TestLifecycleCreditSwitchedOff/trader TestLifecycleCreditSwitchedOff/operator TestClientOpeningTradeAndAllocation TestClientOpeningReplayAndAuthority TestClientOpeningRollback TestClientOpeningLegacy \
    TestDualVenue TestDualVenue/spot-reply-lost TestDualVenue/fx-link-lost TestAnchorSettlement \
    TestDualPairDay TestDualPairDay/BTC-first TestDualPairDay/ETH-first TestBandPendingAtExpiry TestBandPendingAtExpiry/remaining TestBandPendingAtExpiry/flat \
    TestClientDepositDimensions TestClientDepositLegacy TestClientDepositInventory TestClientDepositOrder TestClientDepositOrder/fresh TestClientDepositOrder/legacy \
    TestOpsAllocationArchiveMissingSource TestOpsBatchHistory TestOpsRiskManyFindings TestOpsIntentKey TestOpsCatalogue TestOpsTrace TestOpsTraceLarge TestOpsTraceReference \
    TestOpsTraceFX TestOpsTraceFXNetting TestOpsTraceFXHold TestOpsTraceFXAccount TestOpsTraceFXTerminal TestOpsExternal TestOpsExternalPreview TestOpsReviewLarge TestOpsReviewReceiptTime TestOpsCustomerSnapshot TestOpsUsers TestOpsCashGroups TestOpsAllocationHistory TestOpsAllocationArchive \
    TestOpsFunding TestOpsAllocation TestOpsCashPrecision TestTradeUsesConfiguredPrecision TestDepositFreezePrecision TestOpsCollateral TestOpsDepositPages TestNetUSDWarning TestNetUSDWarning/long TestNetUSDWarning/short TestNetUSDBoard TestNetUSDBoard/LONG TestNetUSDBoard/SHORT TestTraderRiskFrame TestTraderRiskLateLots TestRiskCurrencyNet TestOpsRiskFX TestOpsRiskFXReview TestOpsRiskFXWarnings TestOpsRiskFXPortfolio \
    TestOpsAccessIsolation TestOpsConsoleTLS TestOpsStaffAudit TestOpsHealth TestOpsAuditOutcome \
    TestOpsPolicyChannel TestOpsPolicyTemplates TestOpsPolicyRatings \
    TestRegistryUpgrade TestRegistryLifecycle TestRegistryVenueRacesAndRollback TestRegistryPayments TestRegistryRejectLatePayments \
    TestRegistryOwnTransfer TestRegistryOutstandingAndRouteReferences TestRegistryNetZeroStillBlocks TestRegistryLegacyReceivingAccount TestRegistryConsole TestRegistryLegacyManualClose TestRegistryCurrencyScope TestRegistryHedgeCurrency \
    TestBoardStampDetailBudget TestBoardItemStamps TestBoardTemplateStamps TestBoardProfileStamps \
    TestBoardBudgetStamps TestBoardStampSequence TestBoardStampGap TestBoardStampLegacy \
    TestBoardStampReadScope TestBoardStampUnboundSource TestBoardStampImportJump TestBoardStampAliases \
    TestBoardStampRiskTransitions TestBoardStampRiskHistory TestBoardDepthSignal TestBoardDepthSides \
    TestBoardDepthCut TestBoardDepthFeed TestBoardDepthCharge TestBoardDepthRestored \
    TestBoardDepthStock TestBoardDepthMixed TestBoardDepthSpread \
    TestRuleHistory TestRuleHistoryAtomicLimit TestRuleHistoryAuditPages TestRuleHistoryLateCommit TestRuleHistoryCommitFailure \
    TestPolicySameNameReplacement TestPolicyRatingReplacement TestPolicyScheduleReview TestPolicyReceiptUpgrade \
    TestBoardVenueMarket TestBoardVenueSpot TestBoardVenueDeclined TestBoardVenueBroker TestBoardVenueBrokerDeclined TestBoardVenueBrokerWindow \
    TestBoardCheckMissingCeiling TestBoardCumulativeSpread TestBoardPairSpreadSource TestBoardConsole TestMovementEnvelope TestBoardRulesAndRealQuotes TestBoardRuleWakesOpenPosition TestBoardAuthorityAndLegacyRace TestBoardStopAndIndependentResume TestBoardRevokesClaimWithoutReleasing TestCheckupReadOnlySnapshot TestCheckupAnchorBounds TestCheckupAnchorFiat TestCheckupAnchorBank TestCheckupAnchorScale TestCheckupAnchorCut TestCheckupAnchorProjection \
    TestBoardResumeEvidence TestBoardResumePositionRace TestBoardResumePendingAndOwnership TestBoardResumeLateAcknowledgement TestBoardResumeBrokerAndHalt \
    TestBrokerRecurringAverage TestBrokerDisconnectReplay TestBrokerContract TestBrokerEvidenceAndRollback; do
  grep "PASS: $test " "$out/replay.log"
done
# The full suite never prints frames. Only the exact, disposable monitor
# test may hand observations to the local inbox. Retain receipts only.
if grep -q 'LOCAL_MONITOR ' "$out/replay.log"; then
  echo 'unexpected monitor observations' >&2
  exit 1
fi
python3 -B scripts/monitor_drill.py >"$out/monitor.json"
for source in simulator loopback; do
  for test in V01 V02 V03 V04 V05 V06 V07 V08 V09 V10 V11 V12; do
    grep -F "PASS: TestSpotContract/$source/$test " "$out/replay.log"
  done
done
for venue in Bitstamp Kraken Broker; do
  for test in V01 V02 V03 V04 V05 V06 V07 V08 V09 V10 V11 V12; do
    grep -F "PASS: Test${venue}Contract/$test " "$out/replay.log"
  done
done
if [ "$tags" = integration,pgrestart ]; then
  grep "PASS: TestVenueWindowCrash " "$out/replay.log"
  grep "PASS: TestPostgresCrashAndReplay " "$out/replay.log"
  grep "PASS: TestFaultsPrimaryCrash " "$out/replay.log"
  for case in TestBandCrashAndExpiry TestBandCrashAndExpiry/remaining TestBandCrashAndExpiry/flat; do
    grep -F "PASS: $case " "$out/replay.log"
  done
  python3 -B - "$out/replay.log" <<'PYTHON'
from pathlib import Path
import sys
from scripts.check_infra import pg_evidence
pg_evidence(Path(sys.argv[1]).read_text())
PYTHON
  for test in TestInfraBackupRejectsUnsafeInputs TestInfraColdRestoreAndRollback TestInfraManagedColdRestore TestPressureReplay TestPressureManagedReplay TestPressureLateCompanion; do
    grep -F "PASS: $test " "$out/replay.log"
  done
  for state in open partial canceled remainder-canceled full delayed-full; do
    grep -F "PASS: TestPressureLateCompanion/$state " "$out/replay.log"
  done
fi
sh scripts/check_ops.sh
# Last, so that a receipt stands for everything above.
python3 -B scripts/pg_parts.py "$suite"
if [ "$1" = all ]; then
  mutate all
fi
