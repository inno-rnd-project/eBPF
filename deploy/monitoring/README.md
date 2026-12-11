# deploy/monitoring

kube-prometheus-stack의 운영 설정 patch를 모은 디렉터리다. 본 디렉터리는 monitoring stack 자체의 선언적 정의가 아니라, application observability 영역이 요구하는 설정(retention, TSDB 스토리지, 용량 alert)을 operator가 관리하는 CR에 반영하는 helper다. 값의 산정 근거와 alert 대응 절차는 [docs/monitoring/retention-disk.md](../../docs/monitoring/retention-disk.md)에 있다.

## 구성

`kustomization.yaml`은 `monitoring` namespace에 다음 세 파일을 적용한다.

| 파일 | 대상 | 내용 |
|---|---|---|
| `prometheus-retention-patch.yaml` | Prometheus CR `kube-prometheus-stack-prometheus` | `retention: 40d`, `retentionSize: 40GB` |
| `prometheus-storage-patch.yaml` | 같은 Prometheus CR | `storageClassName: local-path` PVC 60Gi 요청, `nodeSelector`로 hostname이 `gpu`인 노드에 고정 |
| `prometheus-pv-alert.yaml` | PrometheusRule `prometheus-retention-capacity` | recording rule 1개와 디스크, 카디널리티, 메모리, 스토리지 영속성, 이력 부족 alert |

retention patch와 storage patch는 같은 Prometheus CR을 대상으로 하므로 storage patch는 `patches`로 병합된다.

## 적용

```sh
kubectl apply -k deploy/monitoring/
```

평소 값 변경은 `kubectl patch`로 하지 않고 `prometheus-retention-patch.yaml`을 고친 뒤 위 명령으로 적용한다. 디스크가 급히 찰 때의 임시 축소만 [retention-disk.md](../../docs/monitoring/retention-disk.md)의 "retention 축소 fallback 절차"를 따르고, 회복한 뒤에는 그 절차의 마지막 단계대로 이 파일의 값을 고쳐 다시 적용한다.

## 사전 점검

- Prometheus CR을 바꾸면 pod가 다시 만들어진다. 스토리지가 영속인지 먼저 확인한다 (`kubectl get pod -n monitoring prometheus-kube-prometheus-stack-prometheus-0 -o jsonpath='{.spec.volumes}'`에서 emptyDir 여부)
- storage patch는 `local-path` StorageClass와 hostname이 `gpu`인 노드를 전제로 한다. 다른 클러스터에서는 두 값을 그 클러스터에 맞게 고친다
- retention을 줄일 때는 31일 하한을 지킨다. 이유와 절차는 retention-disk.md의 "retention 산정 근거와 디스크 사용량 추정", "retention 축소 fallback 절차" 절을 따른다
- helm upgrade 뒤에는 `kubectl apply -k deploy/monitoring/`을 다시 적용하고 PVC가 유지되는지 확인한다
