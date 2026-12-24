// Mirror of internal/extract's IsFirstPart: the file extraction starts
// from — part 1 of a multi-part RAR or 7z set, a plain .rar, or a
// zip/tar/7z archive (single file). Keep in sync with detect.go.

const partNN = /^(.+)\.part(\d+)\.rar$/i
const plainRar = /^(.+)\.rar$/i
const splitSevenZip = /^(.+)\.7z\.(\d{3,})$/i
const singleFile = /\.(zip|7z|tar\.gz|tgz|tar\.bz2|tbz2)$/i

export function isFirstArchivePart(filename: string): boolean {
  const m = partNN.exec(filename) ?? splitSevenZip.exec(filename)
  if (m) return Number(m[2]) === 1
  return plainRar.test(filename) || singleFile.test(filename)
}
