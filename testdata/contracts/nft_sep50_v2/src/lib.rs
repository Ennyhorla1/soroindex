//! All 11 SEP-50 `NonFungibleToken` functions and all six SEP-50 0.2.0
//! events, declaring `sep=50`.
//!
//! Follows stellar/stellar-protocol `ecosystem/sep-0050.md`, Version 0.2.0
//! (Updated 2026-12-11), read at commit 347763fe47. The functions are
//! unchanged from 0.1.0. The events are copied from 0.2.0's "Events"
//! section, which changed two shapes and added two events:
//!
//! - `approve` and `approve_for_all` carry their data as a map with `Symbol`
//!   keys (0.1.0 listed the values, and `nft_sep50` reads that as a vec);
//! - `metadata` (single value) and `batch_metadata` (map) are new.
//!
//! This crate deliberately does not use `nft_common`, whose events are the
//! 0.1.0 shapes, so the spec holds exactly one entry per event name.
//!
//! `__constructor`, `mint`, `refresh_metadata` and `set_base_uri` are admin
//! setup, not part of SEP-50. The last two exist because SEP-50 0.2.0 says a
//! contract MUST emit `metadata` or `batch_metadata` when a token's metadata
//! changes after mint.
#![no_std]
use soroban_sdk::{
    contract, contracterror, contractevent, contractimpl, contractmeta, contracttype,
    panic_with_error, Address, Bytes, Env, String,
};

contractmeta!(key = "sep", val = "50");

const DAY_IN_LEDGERS: u32 = 17_280;
const BUMP: u32 = 30 * DAY_IN_LEDGERS;
const THRESHOLD: u32 = BUMP - DAY_IN_LEDGERS;

/// Longest base URI `token_uri` accepts, so the URI fits a fixed buffer.
const MAX_BASE_URI: u32 = 200;

#[contracterror]
#[derive(Copy, Clone, Debug, Eq, PartialEq, PartialOrd, Ord)]
#[repr(u32)]
pub enum NftError {
    NotInitialized = 1,
    NonExistentToken = 2,
    IncorrectOwner = 3,
    InsufficientApproval = 4,
    InvalidApprover = 5,
    InvalidLiveUntilLedger = 6,
    BaseUriTooLong = 7,
    TokenIdOverflow = 8,
    NoTokens = 9,
}

#[contracttype]
#[derive(Clone)]
pub struct ApprovalData {
    pub approved: Address,
    pub live_until_ledger: u32,
}

#[contracttype]
#[derive(Clone)]
pub struct OperatorKey {
    pub owner: Address,
    pub operator: Address,
}

#[contracttype]
#[derive(Clone)]
pub enum DataKey {
    Admin,
    Name,
    Symbol,
    BaseUri,
    NextId,
    Owner(u32),
    Balance(Address),
    Approval(u32),
    Operator(OperatorKey),
}

/// The transfer event is emitted when an NFT is transferred from one address
/// to another.
#[contractevent(data_format = "single-value")]
pub struct Transfer {
    /// The address holding the token that was transferred
    #[topic]
    pub from: Address,
    /// The address that received the token
    #[topic]
    pub to: Address,
    /// The identifier of the transferred token
    pub token_id: u32,
}

/// The "approve" event is emitted when an owner grants another address
/// permission to manage a specific token.
#[contractevent]
pub struct Approve {
    /// The owner of the token
    #[topic]
    pub owner: Address,
    /// The identifier of the token
    #[topic]
    pub token_id: u32,
    /// The approved address
    pub approved: Address,
    /// The expiration ledger
    pub live_until_ledger: u32,
}

/// The "approve for all event" is emitted when an owner grants or revokes
/// permission for an operator to manage all of their NFTs.
#[contractevent]
pub struct ApproveForAll {
    /// The owner of the tokens
    #[topic]
    pub owner: Address,
    /// The operator receiving or losing permission
    pub operator: Address,
    /// The expiration ledger. If `0`, the approval is revoked
    pub live_until_ledger: u32,
}

/// The `mint` event is emitted when a token is minted.
#[contractevent(data_format = "single-value")]
pub struct Mint {
    /// The address to hold the newly minted token
    #[topic]
    pub to: Address,
    /// The identifier of the minted token
    pub token_id: u32,
}

/// The `metadata` event is emitted when the metadata of a token changes after
/// mint.
#[contractevent(data_format = "single-value")]
pub struct Metadata {
    /// The identifier of the token whose metadata changed
    pub token_id: u32,
}

/// The `batch_metadata` event is emitted when the metadata of a consecutive
/// range of tokens changes at once.
#[contractevent]
pub struct BatchMetadata {
    /// The identifier of the first token of the range
    pub from_token_id: u32,
    /// The identifier of the last token of the range, included
    pub to_token_id: u32,
}

fn bump_instance(env: &Env) {
    env.storage().instance().extend_ttl(THRESHOLD, BUMP);
}

fn get_instance<V: soroban_sdk::TryFromVal<Env, soroban_sdk::Val>>(env: &Env, key: &DataKey) -> V {
    bump_instance(env);
    env.storage()
        .instance()
        .get(key)
        .unwrap_or_else(|| panic_with_error!(env, NftError::NotInitialized))
}

fn set_persistent<V: soroban_sdk::IntoVal<Env, soroban_sdk::Val>>(env: &Env, key: &DataKey, v: &V) {
    env.storage().persistent().set(key, v);
    env.storage().persistent().extend_ttl(key, THRESHOLD, BUMP);
}

fn require_admin(env: &Env) {
    let admin: Address = get_instance(env, &DataKey::Admin);
    admin.require_auth();
}

fn check_base_uri(env: &Env, base_uri: &String) {
    if base_uri.len() > MAX_BASE_URI {
        panic_with_error!(env, NftError::BaseUriTooLong);
    }
}

/// Moves `token_id` and clears its approval, as SEP-50 requires.
fn move_token(env: &Env, from: Address, to: Address, token_id: u32) {
    if Nft::owner_of(env.clone(), token_id) != from {
        panic_with_error!(env, NftError::IncorrectOwner);
    }
    env.storage().persistent().remove(&DataKey::Approval(token_id));
    if from != to {
        let from_balance = Nft::balance(env.clone(), from.clone());
        let to_balance = Nft::balance(env.clone(), to.clone());
        set_persistent(env, &DataKey::Balance(from.clone()), &(from_balance - 1));
        set_persistent(env, &DataKey::Balance(to.clone()), &(to_balance + 1));
        set_persistent(env, &DataKey::Owner(token_id), &to);
    }
    Transfer { from, to, token_id }.publish(env);
}

#[contract]
pub struct Nft;

#[contractimpl]
impl Nft {
    pub fn __constructor(env: Env, admin: Address, name: String, symbol: String, base_uri: String) {
        check_base_uri(&env, &base_uri);
        let s = env.storage().instance();
        s.set(&DataKey::Admin, &admin);
        s.set(&DataKey::Name, &name);
        s.set(&DataKey::Symbol, &symbol);
        s.set(&DataKey::BaseUri, &base_uri);
        s.set(&DataKey::NextId, &0u32);
        bump_instance(&env);
    }

    /// Mints the next sequential token to `to`. Admin-gated.
    pub fn mint(env: Env, to: Address) -> u32 {
        require_admin(&env);
        let id: u32 = get_instance(&env, &DataKey::NextId);
        let next = id
            .checked_add(1)
            .unwrap_or_else(|| panic_with_error!(&env, NftError::TokenIdOverflow));
        env.storage().instance().set(&DataKey::NextId, &next);
        let balance = Self::balance(env.clone(), to.clone());
        set_persistent(&env, &DataKey::Owner(id), &to);
        set_persistent(&env, &DataKey::Balance(to.clone()), &(balance + 1));
        Mint { to, token_id: id }.publish(&env);
        id
    }

    /// Tells clients that one token's metadata changed. Admin-gated.
    pub fn refresh_metadata(env: Env, token_id: u32) {
        require_admin(&env);
        Self::owner_of(env.clone(), token_id);
        Metadata { token_id }.publish(&env);
    }

    /// Changes the base URI, which changes every minted token's
    /// `token_uri`, and says so with one `batch_metadata` event. Admin-gated.
    pub fn set_base_uri(env: Env, base_uri: String) {
        require_admin(&env);
        check_base_uri(&env, &base_uri);
        let next: u32 = get_instance(&env, &DataKey::NextId);
        if next == 0 {
            panic_with_error!(&env, NftError::NoTokens);
        }
        env.storage().instance().set(&DataKey::BaseUri, &base_uri);
        BatchMetadata { from_token_id: 0, to_token_id: next - 1 }.publish(&env);
    }

    pub fn balance(env: Env, owner: Address) -> u32 {
        bump_instance(&env);
        let key = DataKey::Balance(owner);
        match env.storage().persistent().get::<_, u32>(&key) {
            Some(b) => {
                env.storage().persistent().extend_ttl(&key, THRESHOLD, BUMP);
                b
            }
            None => 0,
        }
    }

    /// Panics for a token that does not exist, as SEP-50 specifies.
    pub fn owner_of(env: Env, token_id: u32) -> Address {
        bump_instance(&env);
        let key = DataKey::Owner(token_id);
        let owner: Address = env
            .storage()
            .persistent()
            .get(&key)
            .unwrap_or_else(|| panic_with_error!(&env, NftError::NonExistentToken));
        env.storage().persistent().extend_ttl(&key, THRESHOLD, BUMP);
        owner
    }

    pub fn transfer(env: Env, from: Address, to: Address, token_id: u32) {
        from.require_auth();
        move_token(&env, from, to, token_id);
    }

    /// `spender` must be the owner, an unexpired operator of the owner, or
    /// the unexpired approved account for `token_id`.
    pub fn transfer_from(env: Env, spender: Address, from: Address, to: Address, token_id: u32) {
        spender.require_auth();
        let owner = Self::owner_of(env.clone(), token_id);
        let allowed = spender == owner
            || Self::is_approved_for_all(env.clone(), owner.clone(), spender.clone())
            || Self::get_approved(env.clone(), token_id) == Some(spender);
        if !allowed {
            panic_with_error!(&env, NftError::InsufficientApproval);
        }
        move_token(&env, from, to, token_id);
    }

    pub fn approve(env: Env, approver: Address, approved: Address, token_id: u32, live_until_ledger: u32) {
        approver.require_auth();
        let owner = Self::owner_of(env.clone(), token_id);
        if approver != owner && !Self::is_approved_for_all(env.clone(), owner.clone(), approver.clone()) {
            panic_with_error!(&env, NftError::InvalidApprover);
        }
        let key = DataKey::Approval(token_id);
        // Approving one's own address clears the approval (SEP-50).
        if approved == owner {
            env.storage().persistent().remove(&key);
        } else {
            if live_until_ledger < env.ledger().sequence() {
                panic_with_error!(&env, NftError::InvalidLiveUntilLedger);
            }
            set_persistent(&env, &key, &ApprovalData { approved: approved.clone(), live_until_ledger });
        }
        Approve { owner, token_id, approved, live_until_ledger }.publish(&env);
    }

    /// A `live_until_ledger` of 0 revokes the operator (SEP-50).
    pub fn approve_for_all(env: Env, owner: Address, operator: Address, live_until_ledger: u32) {
        owner.require_auth();
        let key = DataKey::Operator(OperatorKey { owner: owner.clone(), operator: operator.clone() });
        if live_until_ledger == 0 {
            env.storage().persistent().remove(&key);
        } else {
            if live_until_ledger < env.ledger().sequence() {
                panic_with_error!(&env, NftError::InvalidLiveUntilLedger);
            }
            set_persistent(&env, &key, &live_until_ledger);
        }
        ApproveForAll { owner, operator, live_until_ledger }.publish(&env);
    }

    /// Panics for a token that does not exist; an expired approval reads as
    /// none.
    pub fn get_approved(env: Env, token_id: u32) -> Option<Address> {
        Self::owner_of(env.clone(), token_id);
        match env.storage().persistent().get::<_, ApprovalData>(&DataKey::Approval(token_id)) {
            Some(a) if a.live_until_ledger >= env.ledger().sequence() => Some(a.approved),
            _ => None,
        }
    }

    pub fn is_approved_for_all(env: Env, owner: Address, operator: Address) -> bool {
        bump_instance(&env);
        let key = DataKey::Operator(OperatorKey { owner, operator });
        match env.storage().persistent().get::<_, u32>(&key) {
            Some(until) => until >= env.ledger().sequence(),
            None => false,
        }
    }

    pub fn name(env: Env) -> String {
        get_instance(&env, &DataKey::Name)
    }

    pub fn symbol(env: Env) -> String {
        get_instance(&env, &DataKey::Symbol)
    }

    /// `base_uri` followed by the decimal token id. Panics for a token that
    /// does not exist, as SEP-50 specifies.
    pub fn token_uri(env: Env, token_id: u32) -> String {
        Self::owner_of(env.clone(), token_id);
        let base: String = get_instance(&env, &DataKey::BaseUri);
        let mut buf = [0u8; MAX_BASE_URI as usize];
        let n = base.len() as usize;
        base.copy_into_slice(&mut buf[..n]);
        let mut uri = Bytes::from_slice(&env, &buf[..n]);
        let mut digits = [0u8; 10];
        let mut i = digits.len();
        let mut v = token_id;
        loop {
            i -= 1;
            digits[i] = b'0' + (v % 10) as u8;
            v /= 10;
            if v == 0 {
                break;
            }
        }
        uri.extend_from_slice(&digits[i..]);
        let mut out = [0u8; MAX_BASE_URI as usize + 10];
        let len = uri.len() as usize;
        uri.copy_into_slice(&mut out[..len]);
        String::from_bytes(&env, &out[..len])
    }
}
