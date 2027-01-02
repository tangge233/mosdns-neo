/*
 * Copyright (C) 2020-2022, IrineSistiana
 *
 * This file is part of mosdns-neo.
 *
 * mosdns-neo is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * mosdns-neo is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

package dynamic_domain_set

import (
	"strconv"

	"github.com/prometheus/client_golang/prometheus"
)

type metricSet struct {
	refreshTotal      prometheus.Counter
	refreshErrTotal   prometheus.Counter
	lastSuccess       prometheus.GaugeFunc
	rulesCurrent      prometheus.GaugeFunc
	sourceRules       *prometheus.GaugeVec
	sourceFetchErr    *prometheus.CounterVec
	sourceLastSuccess *prometheus.GaugeVec
}

func newMetricSet(tag string, d *DynamicDomainSet) *metricSet {
	lb := prometheus.Labels{"tag": tag}
	return &metricSet{
		refreshTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "refresh_total",
			Help:        "The total number of refresh cycles for remote rule lists",
			ConstLabels: lb,
		}),
		refreshErrTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name:        "refresh_err_total",
			Help:        "The total number of refresh cycles that failed or had source errors",
			ConstLabels: lb,
		}),
		lastSuccess: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name:        "last_success_timestamp_seconds",
			Help:        "The Unix timestamp of the last fully successful refresh cycle",
			ConstLabels: lb,
		}, func() float64 {
			return float64(d.lastSuccessUnix.Load())
		}),
		rulesCurrent: prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name:        "rules_current",
			Help:        "The number of DNS rules loaded in the active snapshot",
			ConstLabels: lb,
		}, func() float64 {
			return float64(d.rulesCurrent.Load())
		}),
		sourceRules: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "source_rules_current",
			Help:        "The number of DNS rules parsed from a source in the active snapshot",
			ConstLabels: lb,
		}, []string{"source"}),
		sourceFetchErr: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name:        "source_fetch_err_total",
			Help:        "The total number of failed fetch or validation attempts for a source",
			ConstLabels: lb,
		}, []string{"source"}),
		sourceLastSuccess: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name:        "source_last_success_timestamp_seconds",
			Help:        "The Unix timestamp of the last successful fetch for a source",
			ConstLabels: lb,
		}, []string{"source"}),
	}
}

func (m *metricSet) collectors() []prometheus.Collector {
	return []prometheus.Collector{
		m.refreshTotal,
		m.refreshErrTotal,
		m.lastSuccess,
		m.rulesCurrent,
		m.sourceRules,
		m.sourceFetchErr,
		m.sourceLastSuccess,
	}
}

func sourceLabelValue(index int) string {
	return strconv.Itoa(index)
}
