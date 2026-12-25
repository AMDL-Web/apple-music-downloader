import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

// Shared by path selection and the native runner. Empty filters run the
// entire package; keep the expensive platform-independent suites on Linux.
export const windowsTests = {
  'internal/hooks': '',
  'internal/sysproc': '',
  'internal/local': '',
  'apps/amdl/internal/service': '',
  'internal/db': 'Test(InspectRuntimeConfig|ReadOnlySQLiteURI|MigrateFromEveryHistoricalSchemaTo13)',
  'internal/config': 'Test(LoadEnv|UnreadEnv|IsGeneratedFile|LoadPartial|LayeredStore|EnsureFile|WriteFileAtomic)',
  'internal/drm': 'Test.*DACL',
  'internal/usertoken': 'Test.*DACL',
  'internal/server': 'Test(Bootstrap|MigrationE2E)',
  'internal/media': 'Test.*(Rename|Windows|Finalize|CopyIntoPlace|WriteFileAtomic|OutputLock)',
  'internal/api': 'Test(EvaluateStorageRelation|StorageProbe)',
};

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  for (const [pkg, filter] of Object.entries(windowsTests)) {
    const args = ['test', '-count=1', '-v', ...(filter ? ['-run', filter] : []), `./${pkg}`];
    execFileSync('go', args, { stdio: 'inherit' });
  }
}
