package services

import (
	"context"

	"github.com/Fabric-Labs/polyester-sdk-go/codecs"
	"github.com/Fabric-Labs/polyester-sdk-go/codecs/decode"
	"github.com/Fabric-Labs/polyester-sdk-go/errors"
	analyticsv1 "github.com/Fabric-Labs/polyester-sdk-go/gen/chain/analytics/v1"
	"github.com/Fabric-Labs/polyester-sdk-go/gen/chain/analytics/v1/chainanalyticsv1connect"
	"github.com/Fabric-Labs/polyester-sdk-go/models"
	"github.com/Fabric-Labs/polyester-sdk-go/transport"
)

// ChainAnalyticsService reads public Polyester chain analytics.
//
// GetZippedAssetSupply, GetZippedAssetSupplyGroup and GetUnifiedAssetBalances
// answer their value columns on a dense grid of UTC-aligned buckets:
// start_ts_sec is the window's start and end_ts_sec its inclusive end (the
// time of the request when 0), each rounded down to a multiple of the bucket
// duration; points is (end_ts_sec - start_ts_sec) / bucket duration + 1, and
// every value column, of every series of a group, holds exactly points
// values. Value i is the bucket starting at start_ts_sec + i * bucket
// duration: the level at the end of that bucket, except the last, which is
// the level at the window's end: the requested end_ts_sec (or the time of the
// request when 0), which can be earlier than that bucket's end. The returned
// end_ts_sec is the last bucket's start, not that time, so two reads that
// return the same end_ts_sec can differ in their last value. A bucket with no
// new record repeats the level before it, the last one recorded before the
// window included, and a bucket with no record at or before it is 0.
type ChainAnalyticsService struct {
	transport *transport.Factory
}

func NewChainAnalyticsService(factory *transport.Factory) *ChainAnalyticsService {
	return &ChainAnalyticsService{transport: factory}
}

func (s *ChainAnalyticsService) client() chainanalyticsv1connect.ChainAnalyticsServiceClient {
	return chainanalyticsv1connect.NewChainAnalyticsServiceClient(s.transport.HTTP, s.transport.Config.APIURL, s.transport.ConnectOptions(false)...)
}

func (s *ChainAnalyticsService) GetZippedAssetSupply(ctx context.Context, zippedAssetID uint32, rangeKey, bucket string, startTsSec, endTsSec uint32) (models.ApiData, error) {
	rng, err := codecs.ResolveAnalyticsRange(rangeKey)
	if err != nil {
		return models.ApiData{}, err
	}
	req := &analyticsv1.GetZippedAssetSupplyRequest{
		ZippedAssetId: zippedAssetID,
		Range:         rng,
		Bucket:        bucket,
		StartTsSec:    startTsSec,
		EndTsSec:      endTsSec,
	}
	return UnaryPublic(ctx, s.transport, s.client().GetZippedAssetSupply, req, func(msg *analyticsv1.GetZippedAssetSupplyResponse) models.ApiData {
		return decode.APIDataFromProtoMust(msg)
	})
}

func (s *ChainAnalyticsService) GetZippedAssetSupplyGroup(ctx context.Context, groupID, rangeKey, bucket string, startTsSec, endTsSec uint32) (models.ApiData, error) {
	rng, err := codecs.ResolveAnalyticsRange(rangeKey)
	if err != nil {
		return models.ApiData{}, err
	}
	req := &analyticsv1.GetZippedAssetSupplyGroupRequest{
		GroupId:    groupID,
		Range:      rng,
		Bucket:     bucket,
		StartTsSec: startTsSec,
		EndTsSec:   endTsSec,
	}
	return UnaryPublicDecoded(ctx, s.transport, s.client().GetZippedAssetSupplyGroup, req, decode.ZippedAssetSupplyGroupFromProto)
}

func (s *ChainAnalyticsService) GetUnifiedAssetBalances(ctx context.Context, assetID uint32, rangeKey, bucket string, startTsSec, endTsSec uint32) (models.ApiData, error) {
	if assetID == 0 {
		return models.ApiData{}, &errors.ValidationError{Msg: "asset_id must be positive"}
	}
	rng, err := codecs.ResolveAnalyticsRange(rangeKey)
	if err != nil {
		return models.ApiData{}, err
	}
	req := &analyticsv1.GetUnifiedAssetBalancesRequest{
		AssetId:    assetID,
		Range:      rng,
		Bucket:     bucket,
		StartTsSec: startTsSec,
		EndTsSec:   endTsSec,
	}
	return UnaryPublic(ctx, s.transport, s.client().GetUnifiedAssetBalances, req, func(msg *analyticsv1.GetUnifiedAssetBalancesResponse) models.ApiData {
		return decode.APIDataFromProtoMust(msg)
	})
}
