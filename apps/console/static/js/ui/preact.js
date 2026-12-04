// The one import site of the vendored Preact+htm bundle. The bundle has no
// Fragment export: return arrays (with keys) where a component has several
// roots.
import { h, Component } from '../../vendor/htm-preact-standalone-3.1.1.mjs';

export {
  html,
  render,
  h,
  Component,
  createContext,
  useState,
  useReducer,
  useEffect,
  useLayoutEffect,
  useRef,
  useMemo,
  useCallback,
  useContext,
} from '../../vendor/htm-preact-standalone-3.1.1.mjs';

function shallowEqual(a, b) {
  if (a === b) return true;
  const ak = Object.keys(a);
  const bk = Object.keys(b);
  if (ak.length !== bk.length) return false;
  for (let i = 0; i < ak.length; i++) {
    const k = ak[i];
    if (a[k] !== b[k]) return false;
  }
  return true;
}

/**
 * Shallow-memoized component wrapper (preact/compat's memo, absent from the
 * standalone bundle). Preserves hooks inside `fn` by rendering `h(fn, props)`.
 */
export function memo(fn, equal = shallowEqual) {
  class Memo extends Component {
    shouldComponentUpdate(nextProps) {
      return !equal(this.props, nextProps);
    }
    render(props) {
      return h(fn, props);
    }
  }
  Memo.displayName = `Memo(${fn.displayName || fn.name || 'Component'})`;
  return Memo;
}
