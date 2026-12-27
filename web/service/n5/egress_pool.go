package n5

import (
	"fmt"
	"github.com/torr9522/n6-ui/database"
	n5model "github.com/torr9522/n6-ui/database/model/n5"
	"github.com/torr9522/n6-ui/util/common"
	"strings"
	"time"

	"gorm.io/gorm"
)

type EgressPoolService struct {
}

func (s *EgressPoolService) GeneratePoolTag(id int) string {
	return formatN5Tag("n5-pool", id)
}

func (s *EgressPoolService) GenerateStableTag(id int) string {
	return s.GeneratePoolTag(id)
}

func (s *EgressPoolService) Create(pool *n5model.EgressPool) (*n5model.EgressPool, error) {
	if pool == nil {
		return nil, common.NewError("egress pool is nil")
	}

	strategy := normalizeProtocol(pool.Strategy)
	if strategy == "" {
		strategy = "random"
	}
	if !allowedPoolStrategy(strategy) {
		return nil, common.NewError("invalid pool strategy")
	}

	record := &n5model.EgressPool{
		Name:             normalizeName(pool.Name),
		Remark:           strings.TrimSpace(pool.Remark),
		Strategy:         strategy,
		FallbackType:     normalizeTargetType(pool.FallbackType),
		FallbackTargetId: pool.FallbackTargetId,
		Enabled:          pool.Enabled,
		Tag:              fmt.Sprintf("n5-pool-pending-%d", time.Now().UnixNano()),
	}
	if record.Name == "" {
		return nil, common.NewError("pool name is required")
	}

	err := database.WithWriteLock(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			if record.FallbackType != "" {
				if err := validateTargetTx(tx, record.FallbackType, record.FallbackTargetId); err != nil {
					return err
				}
			}
			if err := tx.Create(record).Error; err != nil {
				return err
			}
			record.Tag = s.GeneratePoolTag(record.Id)
			return tx.Save(record).Error
		})
	})
	if err != nil {
		return nil, err
	}
	return record, nil
}

func (s *EgressPoolService) Get(id int) (*n5model.EgressPool, error) {
	if id <= 0 {
		return nil, common.NewError("invalid pool id")
	}
	record := &n5model.EgressPool{}
	if err := database.GetDB().Model(&n5model.EgressPool{}).Where("id = ?", id).First(record).Error; err != nil {
		return nil, err
	}
	return record, nil
}

func (s *EgressPoolService) List() ([]*n5model.EgressPool, error) {
	records := make([]*n5model.EgressPool, 0)
	err := database.GetDB().Model(&n5model.EgressPool{}).Order("id asc").Find(&records).Error
	return records, err
}

func (s *EgressPoolService) AddMember(poolId int, egressId int, weight int, sortOrder int) (*n5model.EgressPoolMember, error) {
	if poolId <= 0 || egressId <= 0 {
		return nil, common.NewError("invalid pool member")
	}
	if weight <= 0 {
		weight = 1
	}

	var member *n5model.EgressPoolMember
	err := database.WithWriteLock(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			var poolCount int64
			if err := tx.Model(&n5model.EgressPool{}).Where("id = ?", poolId).Count(&poolCount).Error; err != nil {
				return err
			}
			if poolCount == 0 {
				return common.NewError("egress pool not found")
			}
			egress := &n5model.Egress{}
			if err := tx.Model(&n5model.Egress{}).Where("id = ?", egressId).First(egress).Error; err != nil {
				if database.IsNotFound(err) {
					return common.NewError("egress not found")
				}
				return err
			}
			if !egress.Enabled {
				return common.NewError("目标出口已停用，请先启用后再加入出口池")
			}

			rec := &n5model.EgressPoolMember{}
			err := tx.Model(&n5model.EgressPoolMember{}).
				Where("pool_id = ? and egress_id = ?", poolId, egressId).
				First(rec).Error
			if database.IsNotFound(err) {
				rec = &n5model.EgressPoolMember{
					PoolId:    poolId,
					EgressId:  egressId,
					Weight:    weight,
					SortOrder: sortOrder,
					Enabled:   true,
				}
				if sortOrder <= 0 {
					var maxSort int
					tx.Model(&n5model.EgressPoolMember{}).Where("pool_id = ?", poolId).Select("coalesce(max(sort_order), 0)").Scan(&maxSort)
					rec.SortOrder = maxSort + 1
				}
				if err := tx.Create(rec).Error; err != nil {
					return err
				}
				member = rec
				return nil
			}
			if err != nil {
				return err
			}

			rec.Weight = weight
			if sortOrder > 0 {
				rec.SortOrder = sortOrder
			}
			rec.Enabled = true
			if err := tx.Save(rec).Error; err != nil {
				return err
			}
			member = rec
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	return member, nil
}

func (s *EgressPoolService) RemoveMember(poolId int, egressId int) error {
	if poolId <= 0 || egressId <= 0 {
		return common.NewError("invalid pool member")
	}
	return database.WithWriteLock(func() error {
		return database.GetDB().Where("pool_id = ? and egress_id = ?", poolId, egressId).Delete(&n5model.EgressPoolMember{}).Error
	})
}

func (s *EgressPoolService) ListMembers(poolId int) ([]*n5model.EgressPoolMember, error) {
	if poolId <= 0 {
		return nil, common.NewError("invalid pool id")
	}
	members := make([]*n5model.EgressPoolMember, 0)
	err := database.GetDB().Model(&n5model.EgressPoolMember{}).Where("pool_id = ?", poolId).Order("sort_order asc, id asc").Find(&members).Error
	return members, err
}
