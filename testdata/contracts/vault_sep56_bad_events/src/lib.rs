//! SEP-56's two events in the wrong shapes, declaring `sep=56`.
//!
//! The mismatch case for `rules/sep-0056.json`'s events. Each event differs
//! from stellar/stellar-protocol `ecosystem/sep-0056.md`, Version 0.1.2
//! (Updated 2026-11-16), in one way an indexer would trip over:
//!
//! - `deposit` drops the `from` topic, so it has two `Address` topics where
//!   SEP-56 has three;
//! - `withdraw` has the right topics and data types, but its data is a vec,
//!   not the map SEP-56's `#[contractevent]` produces, so a reader looking
//!   up `assets` and `shares` by key finds nothing.
//!
//! The functions only publish the events: this fixture exists for its spec
//! section, not to hold assets.
#![no_std]
use soroban_sdk::{contract, contractevent, contractimpl, contractmeta, Address, Env};

contractmeta!(key = "sep", val = "56");

/// `deposit` without SEP-56's `from` topic.
#[contractevent]
pub struct Deposit {
    #[topic]
    pub operator: Address,
    #[topic]
    pub receiver: Address,
    pub assets: i128,
    pub shares: i128,
}

/// `withdraw` with SEP-56's types, but vec data instead of map data.
#[contractevent(data_format = "vec")]
pub struct Withdraw {
    #[topic]
    pub operator: Address,
    #[topic]
    pub receiver: Address,
    #[topic]
    pub owner: Address,
    pub assets: i128,
    pub shares: i128,
}

#[contract]
pub struct Vault;

#[contractimpl]
impl Vault {
    pub fn deposit(env: Env, assets: i128, receiver: Address, operator: Address) -> i128 {
        operator.require_auth();
        Deposit { operator, receiver, assets, shares: assets }.publish(&env);
        assets
    }

    pub fn withdraw(env: Env, assets: i128, receiver: Address, owner: Address, operator: Address) -> i128 {
        operator.require_auth();
        Withdraw { operator, receiver, owner, assets, shares: assets }.publish(&env);
        assets
    }
}
