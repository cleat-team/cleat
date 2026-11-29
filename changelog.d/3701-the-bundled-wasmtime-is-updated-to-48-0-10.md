---
section: changed
---
- **The bundled wasmtime is updated from 48.0.0 to 48.0.10 (cleat#3701).** The container image and the release binaries now link the official wasmtime
  48.0.10 C library, whose digest is checked when the build fetches it, in place of the 48.0.0 library the `wasmtime-go` module ships. It includes the
  fixes for the wasmtime advisories published for the 48 series: GHSA-2674-w29h-wqvj, GHSA-32h6-97mm-8q3c, GHSA-3982-jqvv-277m, GHSA-3r89-v5mq-j5xf,
  GHSA-43j2-gcp4-m22g, GHSA-5hhx-4wrr-3j9g, GHSA-5m8g-xhq4-4h93, GHSA-5qpp-g3j2-8frx, GHSA-63h4-6cx9-pjfj, GHSA-6fr9-xmw9-5352, GHSA-7v24-42x9-pxf7,
  GHSA-93g3-36p8-x2gc, GHSA-96f6-r43r-8c24, GHSA-9prg-84vf-g5fc, GHSA-9pvw-hwfg-92h5, GHSA-c9gc-w9vx-w86p, GHSA-cfhf-m2cr-62wj, GHSA-f2pq-268w-886c,
  GHSA-f8mm-ggr3-89wh, GHSA-gqmc-89g8-p25r, GHSA-h4wp-g4x3-7398, GHSA-hj27-mpw9-ff4c, GHSA-hmmr-87qq-258j, GHSA-hmwq-g22x-qjw5, GHSA-hw8m-q44c-ggrf,
  GHSA-j2g9-4prp-pf6h, GHSA-j366-h8gg-77pm, GHSA-jqpg-j7w6-42pr, GHSA-jxcf-8qw5-5c33, GHSA-m63x-6p34-q65x, GHSA-m6w2-jwq2-cv2c, GHSA-m9f7-9w4p-gv38,
  GHSA-mghf-wjfp-p5xm, GHSA-mr2v-56j5-cmfc, GHSA-p79w-pv2r-29qp, GHSA-q554-3cjc-rx7p, GHSA-qw58-7h65-crq2, GHSA-r8xh-cgf7-392j, GHSA-rc4p-x33f-vpr2,
  GHSA-vcg5-q8m5-8379, GHSA-w36r-2hch-9xp9, GHSA-w4qr-p94g-mjhv, GHSA-wjc8-633q-pwxr, GHSA-wvgq-g5hf-6gm6, GHSA-xrvr-8678-5wp8. `go install` of a
  tagged version is unchanged and still links the library the module ships; build from a checkout (`make wasmtime-archive` first) to link 48.0.10.
