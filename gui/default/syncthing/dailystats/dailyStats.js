// Copyright (C) 2026 The Syncthing Authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

/* global angular: false, urlbase: false */

angular.module('syncthing.core')
    .filter('shortDeviceID', function () {
        return function (deviceID) {
            if (!deviceID) {
                return '';
            }
            // Keep in sync with shortIDStringLength in app.js and
            // ShortIDStringLength in lib/protocol/deviceid.go.
            return String(deviceID).substring(0, 7);
        };
    })
    .controller('DailyStatsController', ['$scope', '$http', '$filter', function ($scope, $http, $filter) {
        'use strict';

        var PALETTE = [
            '#1f77b4', '#d62728', '#2ca02c', '#ff7f0e', '#9467bd',
            '#17becf', '#bcbd22', '#e377c2', '#7f7f7f', '#8c564b',
            '#006d2c', '#b30000'
        ];

        $scope.ds = {
            loading: false,
            error: '',
            rangeDays: 30,
            metric: 'bytes', // or 'files'
            folder: '',
            device: '',
            data: null,
            chartDays: [],
            chartSeries: [],
            palette: PALETTE
        };

        function folderLabel(id) {
            var folders = ($scope.config && $scope.config.folders) || [];
            for (var i = 0; i < folders.length; i++) {
                if (folders[i].id === id) {
                    return folders[i].label || folders[i].id;
                }
            }
            return id;
        }

        function deviceLabel(id) {
            var devices = ($scope.config && $scope.config.devices) || [];
            for (var i = 0; i < devices.length; i++) {
                if (devices[i].deviceID === id) {
                    return devices[i].name || devices[i].deviceID.substring(0, 7);
                }
            }
            return id ? id.substring(0, 7) : id;
        }

        // Build the aligned day/series model consumed by the chart directive.
        // With no folder selected each series is a folder; with a folder
        // selected and no device each series is a device; with both filters
        // there is a single series.
        function buildChartModel(data) {
            var days = (data.days || []).map(function (d) { return d.date; });
            var seriesMap = {};
            var order = [];

            function keyFor(row) {
                if ($scope.ds.folder && $scope.ds.device) {
                    return 'total';
                }
                if ($scope.ds.folder) {
                    return row.device;
                }
                return row.folder;
            }

            (data.rows || []).forEach(function (row) {
                var key = keyFor(row);
                if (!seriesMap[key]) {
                    seriesMap[key] = {
                        key: key,
                        label: $scope.ds.folder ? deviceLabel(key) : folderLabel(key),
                        filesValues: days.map(function () { return 0; }),
                        bytesValues: days.map(function () { return 0; }),
                        totalFiles: 0,
                        totalBytes: 0
                    };
                    order.push(key);
                }
                var dayIdx = days.indexOf(row.date);
                if (dayIdx >= 0) {
                    seriesMap[key].filesValues[dayIdx] += row.files;
                    seriesMap[key].bytesValues[dayIdx] += row.bytes;
                    seriesMap[key].totalFiles += row.files;
                    seriesMap[key].totalBytes += row.bytes;
                }
            });

            var series = order.map(function (key, idx) {
                var s = seriesMap[key];
                s.color = PALETTE[idx % PALETTE.length];
                return s;
            });
            // Sort legend/series by total volume descending so the dominant
            // folders are easy to spot.
            series.sort(function (a, b) { return b.totalBytes - a.totalBytes; });
            series.forEach(function (s, idx) { s.color = PALETTE[idx % PALETTE.length]; });

            $scope.ds.chartDays = days;
            $scope.ds.chartSeries = series;
        }

        $scope.ds.load = function () {
            $scope.ds.loading = true;
            $scope.ds.error = '';
            var params = { days: $scope.ds.rangeDays };
            if ($scope.ds.folder) {
                params.folder = $scope.ds.folder;
            }
            if ($scope.ds.device) {
                params.device = $scope.ds.device;
            }
            $http.get(urlbase + '/stats/daily', { params: params })
                .then(function (resp) {
                    $scope.ds.data = resp.data;
                    buildChartModel(resp.data);
                }, function (err) {
                    $scope.ds.data = null;
                    $scope.ds.chartDays = [];
                    $scope.ds.chartSeries = [];
                    $scope.ds.error = ($filter('translate')('Failed to load daily statistics')) ||
                        ('Failed to load daily statistics: ' + (err && err.status ? err.status : 'error'));
                })
                .finally(function () {
                    $scope.ds.loading = false;
                });
        };

        $scope.ds.setRange = function (days) {
            $scope.ds.rangeDays = days;
            $scope.ds.load();
        };

        $scope.ds.metricLabel = function (v) {
            return $scope.ds.metric === 'bytes' ? $filter('binary')(v) : $filter('localeNumber')(v);
        };

        $scope.ds.seriesTotal = function (s) {
            return $scope.ds.metric === 'bytes' ? s.totalBytes : s.totalFiles;
        };

        // Reload whenever the modal is opened from the Actions menu.
        $scope.$on('dailyStats:open', function () {
            $scope.ds.load();
        });

        // Initial load so the panel is ready if opened without the broadcast
        // path (and for any direct embedding).
        $scope.ds.load();
    }])
    .directive('dailyStatsChart', ['$filter', function ($filter) {
        'use strict';

        var SVG_NS = 'http://www.w3.org/2000/svg';
        var W = 960;
        var H = 360;
        var M = { top: 18, right: 24, bottom: 42, left: 72 };

        function el(name, attrs) {
            var node = document.createElementNS(SVG_NS, name);
            Object.keys(attrs || {}).forEach(function (k) {
                node.setAttribute(k, attrs[k]);
            });
            return node;
        }

        return {
            restrict: 'E',
            scope: {
                days: '=',
                series: '=',
                metric: '@'
            },
            link: function (scope, element) {
                function formatValue(v) {
                    if (scope.metric === 'bytes') {
                        return $filter('binary')(v);
                    }
                    return $filter('localeNumber')(v);
                }

                function render() {
                    var days = scope.days || [];
                    var series = scope.series || [];
                    element.empty();
                    if (!days.length || !series.length) {
                        return;
                    }
                    var useBytes = scope.metric !== 'files';
                    function valuesOf(s) {
                        return useBytes ? s.bytesValues : s.filesValues;
                    }

                    var plotW = W - M.left - M.right;
                    var plotH = H - M.top - M.bottom;

                    var maxVal = 1;
                    series.forEach(function (s) {
                        valuesOf(s).forEach(function (v) {
                            if (v > maxVal) {
                                maxVal = v;
                            }
                        });
                    });
                    // Build tidy axis ticks (classic nice-number algorithm).
                    var ticks = niceTicks(maxVal, 5);
                    var niceMax = ticks[ticks.length - 1];

                    var svg = el('svg', {
                        viewBox: '0 0 ' + W + ' ' + H,
                        role: 'img',
                        'aria-label': 'daily synchronization chart',
                        preserveAspectRatio: 'xMidYMid meet'
                    });
                    svg.style.width = '100%';
                    svg.style.height = 'auto';
                    svg.style.display = 'block';

                    // Horizontal grid lines and y labels.
                    ticks.forEach(function (val) {
                        var y = M.top + plotH - (val / niceMax) * plotH;
                        svg.appendChild(el('line', {
                            x1: M.left, y1: y, x2: W - M.right, y2: y,
                            stroke: '#e5e5e5', 'stroke-width': 1
                        }));
                        var label = el('text', {
                            x: M.left - 8, y: y + 4,
                            'text-anchor': 'end', 'font-size': 11, fill: '#666'
                        });
                        label.textContent = formatValue(val);
                        svg.appendChild(label);
                    });

                    // X axis baseline.
                    svg.appendChild(el('line', {
                        x1: M.left, y1: M.top + plotH, x2: W - M.right, y2: M.top + plotH,
                        stroke: '#999', 'stroke-width': 1
                    }));

                    function xFor(i) {
                        if (days.length === 1) {
                            return M.left + plotW / 2;
                        }
                        return M.left + (i * plotW) / (days.length - 1);
                    }
                    function yFor(v) {
                        return M.top + plotH - (v / niceMax) * plotH;
                    }

                    // X labels: at most ~8 evenly spaced dates.
                    var labelStep = Math.max(1, Math.ceil(days.length / 8));
                    days.forEach(function (d, i) {
                        if (i % labelStep !== 0 && i !== days.length - 1) {
                            return;
                        }
                        var x = xFor(i);
                        var txt = el('text', {
                            x: x, y: H - M.bottom + 20,
                            'text-anchor': 'middle', 'font-size': 11, fill: '#666'
                        });
                        // Show MM-DD to keep labels short.
                        txt.textContent = d.length >= 10 ? d.substring(5) : d;
                        svg.appendChild(txt);
                    });

                    // One polyline per series, with hoverable points.
                    series.forEach(function (s) {
                        var vals = valuesOf(s);
                        var points = vals.map(function (v, i) {
                            return xFor(i) + ',' + yFor(v);
                        }).join(' ');
                        var path = el('polyline', {
                            points: points,
                            fill: 'none',
                            stroke: s.color,
                            'stroke-width': 2,
                            'stroke-linejoin': 'round',
                            'stroke-linecap': 'round'
                        });
                        svg.appendChild(path);

                        vals.forEach(function (v, i) {
                            var c = el('circle', {
                                cx: xFor(i), cy: yFor(v), r: 3,
                                fill: '#fff', stroke: s.color, 'stroke-width': 1.5
                            });
                            var title = el('title');
                            title.textContent = s.label + ' · ' + days[i] + ': ' +
                                (useBytes ? formatValue(v) + ' B' : $filter('localeNumber')(v) + ' files');
                            c.appendChild(title);
                            svg.appendChild(c);
                        });
                    });

                    element[0].appendChild(svg);
                }

                function niceNum(range, round) {
                    var exponent = Math.floor(Math.log10(range));
                    var fraction = range / Math.pow(10, exponent);
                    var nf;
                    if (round) {
                        if (fraction < 1.5) { nf = 1; }
                        else if (fraction < 3) { nf = 2; }
                        else if (fraction < 7) { nf = 5; }
                        else { nf = 10; }
                    } else {
                        if (fraction <= 1) { nf = 1; }
                        else if (fraction <= 2) { nf = 2; }
                        else if (fraction <= 5) { nf = 5; }
                        else { nf = 10; }
                    }
                    return nf * Math.pow(10, exponent);
                }

                function niceTicks(max, count) {
                    if (max <= 0) {
                        return [0, 1];
                    }
                    var range = niceNum(max, false);
                    var step = niceNum(range / (count - 1), true);
                    var top = Math.ceil(max / step) * step;
                    var out = [];
                    for (var v = 0; v <= top + step * 1e-6; v += step) {
                        out.push(Math.round(v * 1e6) / 1e6);
                    }
                    return out;
                }

                scope.$watchGroup(['days', 'series', 'metric'], render);
            }
        };
    }]);
